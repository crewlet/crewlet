package engine

import (
	"context"
	"database/sql"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/store"
)

// keptReadings is what this node last kept of each sign-in's windows in its
// own file (`llm_sign_in_window`), so a heartbeat writes only what is newer.
type keptReadings struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

// keepReadings writes every window a harness entry's sign-in heard since it
// was last kept, and drops each that has turned over since: what
// [Engine.recallReadings] reads back after a restart. A reading counts as kept
// once its write landed, so the next heartbeat writes what this one could not.
func (e *Engine) keepReadings(ctx context.Context, c *Company) {
	if e.backends == nil || e.backends.Store == nil || c == nil || c.Models == nil {
		return
	}
	type row struct {
		signIn string
		limit  harness.Limit
	}
	var fresh []row
	held := map[string]time.Time{}
	k := &e.readings
	k.mu.Lock()
	for _, p := range c.Models.All() {
		agent, ok := p.(*harness.Provider)
		if !ok {
			continue
		}
		signIn := string(agent.SignInID())
		for _, l := range agent.Plan().State(e.now()).Limits {
			id := signIn + "\x00" + l.Key()
			held[id] = l.Seen
			if l.Seen.After(k.seen[id]) {
				fresh = append(fresh, row{signIn: signIn, limit: l})
			}
		}
	}
	k.mu.Unlock()
	if len(fresh) == 0 {
		return
	}
	err := e.backends.Store.Tx(ctx, func(tx *sql.Tx) error {
		for _, r := range fresh {
			l := r.limit
			var used sql.NullFloat64
			if l.Used != nil {
				used = sql.NullFloat64{Float64: *l.Used, Valid: true}
			}
			var resets sql.NullInt64
			if !l.ResetsAt.IsZero() {
				resets = sql.NullInt64{Int64: store.EncodeTime(l.ResetsAt), Valid: true}
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO llm_sign_in_window
				(sign_in, win, model, hours, state, used, resets_at, seen) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT (sign_in, win, model) DO UPDATE SET hours = excluded.hours,
				state = excluded.state, used = excluded.used, resets_at = excluded.resets_at,
				seen = excluded.seen WHERE excluded.seen > llm_sign_in_window.seen`,
				r.signIn, string(l.Window), l.Model, l.Hours, string(l.State), used, resets,
				store.EncodeTime(l.Seen)); err != nil {
				return err
			}
		}
		// A MODEL'S WINDOW IS WHATEVER THE VENDOR NAMES IT, so a name it stops
		// using is a row nothing else ends.
		_, err := tx.ExecContext(ctx, `DELETE FROM llm_sign_in_window WHERE seen < ?`,
			store.EncodeTime(e.now().Add(-harness.LongestWindow)))
		return err
	})
	if err != nil {
		log.WarnContext(ctx, "llm_sign_in_windows_unkept", "error", err.Error(),
			"detail", "a restart before the next heartbeat starts these sign-ins with no reading")
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.seen = held
}

// recallReadings reads back what this node kept of c's sign-ins' windows into
// their plans, each as heard ([harness.Limit.Heard]): the file does not say
// which node made a reading, so a restarted node publishes none as its own
// until it reads the sign-in or a call reports again. A kept reading replaces
// none as new or newer ([harness.Plan.Heard]), so the recall at every apply
// never turns a reading this node made heard.
func (e *Engine) recallReadings(ctx context.Context, c *Company) {
	if e.backends == nil || e.backends.Store == nil || c == nil || c.Models == nil {
		return
	}
	plans := map[string]*harness.Plan{}
	for _, p := range c.Models.All() {
		if agent, ok := p.(*harness.Provider); ok {
			plans[string(agent.SignInID())] = agent.Plan()
		}
	}
	if len(plans) == 0 {
		return
	}
	err := e.backends.Store.Read(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx,
			`SELECT sign_in, win, model, hours, state, used, resets_at, seen FROM llm_sign_in_window`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var (
				signIn, window, model, state string
				hours                        int
				used                         sql.NullFloat64
				resets                       sql.NullInt64
				seen                         int64
			)
			if err := rows.Scan(&signIn, &window, &model, &hours, &state, &used, &resets, &seen); err != nil {
				return err
			}
			plan := plans[signIn]
			if plan == nil || !llm.LimitWindow(window).Valid() || !llm.LimitState(state).Valid() {
				continue
			}
			r := llm.LimitReading{Window: llm.LimitWindow(window), Hours: hours, Model: model,
				State: llm.LimitState(state)}
			if used.Valid {
				u := used.Float64
				r.Used = &u
			}
			if resets.Valid {
				r.ResetsAt = store.DecodeTime(resets.Int64)
			}
			plan.Heard([]harness.Limit{{LimitReading: r, Seen: store.DecodeTime(seen)}})
		}
		return rows.Err()
	})
	if err != nil {
		log.WarnContext(ctx, "llm_sign_in_windows_unread", "error", err.Error(),
			"detail", "these sign-ins start with no reading until their next call reports one")
	}
}
