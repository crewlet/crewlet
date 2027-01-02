package statelog

import (
	"cmp"
	"context"
	"database/sql"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/store"
)

// alarmGauge is the instrument every firing alarm sets.
const alarmGauge = metrics.AlarmActive

// Tracker turns successive evaluations into a log line per transition, a
// gauge an operator's collector scrapes, and an [AlarmTransition] handed on
// ([Tracker.OnTransition]; package doc, "A node's alarm transition is the
// record its wake derives from"). Lines and wakes follow transitions, not the
// level: a level re-said every [AlarmInterval] cannot say when it STARTED. The
// gauge is a level, one series per kind, 1 while the alarm holds on any log
// and 0 when it clears, never deleted: a vanished series reads as a node that
// stopped reporting. An instance raised again within [RelapseWindow] of
// clearing is a new raise aged from its run's first.
//
// Safe for concurrent use: the heartbeat and the trim tick evaluate on
// different goroutines, and the health envelope reads [Tracker.Standing].
type Tracker struct {
	rec *metrics.Recorder
	now func() time.Time

	// logger takes the transition lines: the package's own outside a test.
	logger *slog.Logger

	mu     sync.Mutex
	firing map[instance]firing
	// lapsed is every instance cleared within the last [ExplainsFor], with its
	// run's first raise, which a raise within [RelapseWindow] resumes.
	lapsed map[instance]lapse

	// node and handOn are who is told of every transition, and as which
	// node ([Tracker.OnTransition]); a nil handOn tells nobody.
	node   string
	handOn func(AlarmTransition)

	// said is what the latest evaluation left standing, replaced whole by the
	// next, and observed whether any has run; both for [Tracker.Standing] and
	// [Tracker.Marks].
	said     stood
	observed bool

	// latest is the latest evaluation's alarms, for [Tracker.Latest].
	latest []Alarm

	// recalled is that what stood before a restart was read back by a report,
	// ahead of the first evaluation.
	recalled bool

	// kept keeps the instances up, and the lapses, across a restart; nil
	// keeps them in memory alone.
	kept *store.DB
}

// instance is what the tracker writes ONE PAIR OF LOG LINES for: a kind, plus
// the log it stands on for a per-log kind ([PerLogKinds]) or the one it is
// about for a per-entry one ([PerEntryKinds]).
// Keyed on the kind alone, a second log or entry joining a kind already up, or
// one clearing while another stood, said nothing, and the clear carried the
// last log's detail against the first one's start. Everywhere else the kind is
// the alarm's identity (the gauge, [Tracker.Standing]): an instance keys log
// lines and nothing more.
type instance struct {
	kind   Kind
	domain string
	entry  string
}

// firing is one instance up. told is whether whoever is handed transitions
// took its raise: only a told instance is kept across a restart. run is its
// run's first raise (since, or a raise cleared less than [RelapseWindow]
// before it), which every age reads.
type firing struct {
	since  time.Time
	run    time.Time
	detail string
	told   bool
}

// lapse is an instance that cleared at an instant, and the first raise of the
// run it ended.
type lapse struct {
	run, cleared time.Time
}

// instancesOf is an alarm's instances, each with the detail its lines carry:
// one per model, MCP server, node or log the alarm lists, with that one's own
// measurement, else one with no log carrying the alarm's. The lists decide,
// with no second check of the kind: only a per-entry kind lists entries
// ([Evaluate] alone fills [Alarm.Entries]) and only a per-log kind lists logs
// (the report's test holds both directions). An [AlarmDomain] naming several
// logs is an instance per log.
func instancesOf(a Alarm) ([]instance, []string) {
	if len(a.Entries) > 0 {
		keys := make([]instance, 0, len(a.Entries))
		details := make([]string, 0, len(a.Entries))
		for _, e := range a.Entries {
			keys = append(keys, instance{kind: a.Kind, entry: e.Key})
			details = append(details, e.Detail)
		}
		return keys, details
	}
	if len(a.Domains) == 0 {
		return []instance{{kind: a.Kind}}, []string{a.Detail}
	}
	var keys []instance
	var details []string
	for _, d := range a.Domains {
		for _, domain := range d.Domains {
			keys = append(keys, instance{kind: a.Kind, domain: domain})
			details = append(details, d.Detail)
		}
	}
	return keys, details
}

// NewTracker builds a tracker. A nil recorder records nothing and still logs:
// the alarm is a fact about the company, not about the collector.
func NewTracker(rec *metrics.Recorder, now func() time.Time) *Tracker {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &Tracker{rec: rec, now: now, logger: log, firing: map[instance]firing{},
		lapsed: map[instance]lapse{}}
}

// Remember makes the tracker keep the instances it has up in db, this node's
// own file, and read them back at its first evaluation, so after a restart
// only a change is a transition: one that cleared while the node was down
// clears with its original instant. Set it before then.
func (t *Tracker) Remember(db *store.DB) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.kept = db
}

// OnTransition makes the tracker hand fn every transition from now on,
// stamped as node's, one per instance in the order the evaluation made them.
//
// fn IS CALLED UNDER THE TRACKER'S LOCK, so racing evaluations (the heartbeat,
// the trim tick) hand on in order; it must not block or call the tracker. Set
// it before the first evaluation, or what that one finds up goes to the log
// alone.
func (t *Tracker) OnTransition(node string, fn func(AlarmTransition)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.node, t.handOn = node, fn
}

// transition is one instance's change, as [Tracker.OnTransition] hands it on.
func (t *Tracker) transition(key instance, change TransitionChange, detail string,
	since, at time.Time) AlarmTransition {

	return AlarmTransition{
		ID:   TransitionID(t.node, key.kind, key.domain, key.entry, change, since),
		Node: t.node, Kind: key.kind, Domain: key.domain, Entry: key.entry, Change: change, Detail: detail,
		Since: since, At: at,
	}
}

// Observe records one evaluation and returns the alarms up, in the table's
// order. Each [instance] is raised and cleared on its own in the log.
//
// EVERY KIND IS WRITTEN TO THE GAUGE on every observation, firing or not:
// writing only the firing ones leaves a cleared alarm at 1 for whoever reads
// the metric. The gauge stays one series per kind; a series per log is a label
// kept for every log a deployment ever ran, for what the log line names.
//
// AN INSTANCE THE EVALUATION COULD NOT JUDGE ([Unjudged]) IS KEPT AS IT
// STANDS, its start unmoved, so a source a boot or a stop has not read yet
// does not clear a condition that still holds.
func (t *Tracker) Observe(ctx context.Context, alarms []Alarm, unjudged ...AlarmRef) []Alarm {
	now := t.now()
	type raised struct {
		key    instance
		detail string
		remedy string
	}
	var up []raised
	live := make(map[instance]bool, len(alarms))
	kinds := make(map[Kind]bool, len(alarms))
	for _, a := range alarms {
		kinds[a.Kind] = true
		keys, details := instancesOf(a)
		for i, key := range keys {
			if live[key] {
				// One log listed twice is one instance; the first
				// listing's detail stands.
				continue
			}
			live[key] = true
			up = append(up, raised{key: key, detail: details[i], remedy: a.Remedy})
		}
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	// THE FIRST EVALUATION READS BACK WHAT STOOD BEFORE A RESTART, so only
	// a change is a transition.
	if !t.observed && !t.recalled {
		if err := t.recall(ctx); err != nil {
			t.logger.WarnContext(ctx, "alarm_standing_unread", "error", err.Error(),
				"detail", "the alarms that stood before this node started could not be read, "+
					"so every alarm up now is raised again")
		}
	}
	var made []AlarmTransition
	moved := false
	t.observed = true
	t.latest = slices.Clone(alarms)
	order := make([]Kind, 0, len(alarms))
	for _, a := range alarms {
		if !slices.Contains(order, a.Kind) {
			order = append(order, a.Kind)
		}
	}
	for key, l := range t.lapsed {
		if now.Sub(l.cleared) >= ExplainsFor {
			delete(t.lapsed, key)
		}
	}
	for _, r := range up {
		if was, already := t.firing[r.key]; already {
			// Still up: a moved detail (a lag grows) is not a transition.
			was.detail = r.detail
			t.firing[r.key] = was
			continue
		}
		run, attrs := now, []any{"detail", r.detail, "remedy", r.remedy}
		if l, kept := t.lapsed[r.key]; kept {
			delete(t.lapsed, r.key)
			if now.Sub(l.cleared) < RelapseWindow {
				// RAISED AGAIN INSIDE THE WINDOW: one run, aged from its first
				// raise, so a flapping condition still reaches a person.
				run = l.run
				attrs = append(attrs, "first_raised", run)
			}
		}
		t.firing[r.key] = firing{since: now, run: run, detail: r.detail, told: t.handOn == nil}
		moved = true
		t.logger.WarnContext(ctx, "alarm_raised", r.key.attrs(attrs...)...)
		if t.handOn != nil {
			made = append(made, t.transition(r.key, TransitionFired, r.detail, now, now))
		}
	}
	for _, key := range slices.SortedFunc(maps.Keys(t.firing), compareInstances) {
		if live[key] {
			continue
		}
		if judgedNot(key, unjudged) {
			kinds[key.kind] = true
			if !slices.Contains(order, key.kind) {
				order = append(order, key.kind)
			}
			continue
		}
		was := t.firing[key]
		delete(t.firing, key)
		t.lapsed[key] = lapse{run: was.run, cleared: now}
		moved = true
		t.logger.WarnContext(ctx, "alarm_cleared", key.attrs(
			"for", spoken(now.Sub(was.since)), "detail", was.detail)...)
		if t.handOn != nil {
			made = append(made, t.transition(key, TransitionCleared, was.detail, was.since, now))
		}
	}
	t.said = t.stands(order, now)
	for _, tr := range made {
		t.handOn(tr)
	}
	if moved {
		t.keep(ctx)
	}

	if t.rec != nil {
		for _, kind := range Kinds() {
			value := 0.0
			if kinds[kind] {
				value = 1
			}
			t.rec.Set(alarmGauge, value, metrics.Attrs{"kind": string(kind)})
		}
	}
	return alarms
}

// Hold is alarms with every instance that stands here and that its evaluation could not judge ([Unjudged]), as it was last
// judged: so a report says of it what this node's gauge and wakes do, and not that it ended. One that is asked for before
// the first evaluation reads back what stood before a restart, as that does; unread, it is left to that one to say.
func (t *Tracker) Hold(ctx context.Context, alarms []Alarm, unjudged []AlarmRef) []Alarm {
	live := map[instance]bool{}
	at := map[Kind]int{}
	out := slices.Clone(alarms)
	for i, a := range out {
		at[a.Kind] = i
		keys, _ := instancesOf(a)
		for _, key := range keys {
			live[key] = true
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.observed && !t.recalled {
		t.recalled = t.recall(ctx) == nil
	}
	holds := func(key instance) bool {
		_, stands := t.firing[key]
		return stands && !live[key] && judgedNot(key, unjudged)
	}
	for _, last := range t.latest {
		if _, listed := at[last.Kind]; listed {
			continue
		}
		// AS IT WAS LISTED, in its order and under its headline, less what was judged and is over.
		if a, left := only(last, holds); left {
			at[a.Kind], out = len(out), append(out, a)
			keys, _ := instancesOf(a)
			for _, key := range keys {
				live[key] = true
			}
		}
	}
	for _, key := range slices.SortedFunc(maps.Keys(t.firing), compareInstances) {
		if !holds(key) {
			continue
		}
		i, listed := at[key.kind]
		if !listed {
			a, known := recalled(key, t.firing[key].detail)
			if !known {
				continue // an older build's, which nothing judges any more
			}
			i = len(out)
			at[key.kind], out = i, append(out, a)
		}
		out[i] = t.with(out[i], key)
	}
	slices.SortStableFunc(out, func(a, b Alarm) int { return tableIndex(a.Kind) - tableIndex(b.Kind) })
	return out
}

// only is a with no more than the instances that holds answers for, and whether there is one. Its headline is its own while
// that is still one of theirs.
func only(a Alarm, holds func(instance) bool) (Alarm, bool) {
	if len(a.Entries) == 0 && len(a.Domains) == 0 {
		return a, holds(instance{kind: a.Kind})
	}
	said := false
	var first string
	kept := func(detail string) {
		said = said || detail == a.Detail
		first = cmp.Or(first, detail)
	}
	entries, domains := a.Entries, a.Domains
	a.Entries, a.Domains = nil, nil
	for _, e := range entries {
		if holds(instance{kind: a.Kind, entry: e.Key}) {
			a.Entries = append(a.Entries, e)
			kept(e.Detail)
		}
	}
	for _, d := range domains {
		d.Domains = slices.DeleteFunc(slices.Clone(d.Domains), func(name string) bool { return !holds(instance{kind: a.Kind, domain: name}) })
		if len(d.Domains) > 0 {
			a.Domains = append(a.Domains, d)
			kept(d.Detail)
		}
	}
	if !said && first != "" {
		a.Detail = first
	}
	return a, len(a.Entries)+len(a.Domains) > 0
}

// recalled is key's alarm with none of its instances, in the table's words and with detail: one that stood before a restart.
func recalled(key instance, detail string) (Alarm, bool) {
	title, person, known := PersonWords(key.kind)
	_, remedy, _ := Describe(key.kind)
	return Alarm{Kind: key.kind, Title: title, Person: person, Detail: detail, Remedy: remedy}, known
}

// with is a listing key too, as the latest evaluation had it.
func (t *Tracker) with(a Alarm, key instance) Alarm {
	was := t.firing[key]
	var last Alarm
	if i := slices.IndexFunc(t.latest, func(a Alarm) bool { return a.Kind == key.kind }); i >= 0 {
		last = t.latest[i]
	}
	switch {
	case key.entry != "":
		entry := AlarmEntry{Key: key.entry, Detail: was.detail, Since: was.run}
		if i := slices.IndexFunc(last.Entries, func(e AlarmEntry) bool { return e.Key == key.entry }); i >= 0 {
			entry = last.Entries[i]
		}
		a.Entries = append(slices.Clip(a.Entries), entry)
		slices.SortFunc(a.Entries, func(a, b AlarmEntry) int { return cmp.Compare(a.Key, b.Key) })
	case key.domain != "":
		entry := AlarmDomain{Domains: []string{key.domain}, Detail: was.detail}
		if i := slices.IndexFunc(last.Domains, func(d AlarmDomain) bool { return slices.Contains(d.Domains, key.domain) }); i >= 0 {
			entry.Term, entry.Since = last.Domains[i].Term, last.Domains[i].Since
		}
		a.Domains = withEntry(slices.Clone(a.Domains), entry)
	}
	return a
}

// judgedNot reports whether key is among the instances an evaluation could not
// judge.
func judgedNot(key instance, unjudged []AlarmRef) bool {
	return slices.ContainsFunc(unjudged, func(r AlarmRef) bool {
		return r.Kind == key.kind && (r.Entry == "" || r.Entry == key.entry) && (r.Domain == "" || r.Domain == key.domain)
	})
}

// recall reads back the instances that stood when this node last kept them,
// and those cleared within [ExplainsFor]. An unreadable file recalls nothing, so
// every standing instance is raised again.
func (t *Tracker) recall(ctx context.Context) error {
	if t.kept == nil {
		return nil
	}
	return t.kept.Read(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx,
			`SELECT kind, domain, entry, since, run, cleared, detail FROM alarm_standing`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var key instance
			var kind string
			var since int64
			var run, cleared sql.NullInt64
			var was firing
			if err := rows.Scan(&kind, &key.domain, &key.entry, &since, &run, &cleared, &was.detail); err != nil {
				return err
			}
			key.kind, was.since, was.run, was.told = Kind(kind), store.DecodeTime(since), store.DecodeTime(since), true
			if run.Valid {
				was.run = store.DecodeTime(run.Int64)
			}
			if cleared.Valid {
				t.lapsed[key] = lapse{run: was.run, cleared: store.DecodeTime(cleared.Int64)}
				continue
			}
			t.firing[key] = was
		}
		return rows.Err()
	})
}

// Told records that the raise with transition id was taken by whoever is told
// of transitions, so its instance is kept across a restart from now on.
func (t *Tracker) Told(ctx context.Context, id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for key, was := range t.firing {
		if !was.told && TransitionID(t.node, key.kind, key.domain, key.entry, TransitionFired, was.since) == id {
			was.told = true
			t.firing[key] = was
			t.keep(ctx)
			return
		}
	}
}

// keep replaces what was kept with the told instances up now and those cleared
// within [ExplainsFor]. An untold raise is not kept, so a restart before it is
// taken raises it again.
func (t *Tracker) keep(ctx context.Context) {
	if t.kept == nil {
		return
	}
	err := t.kept.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM alarm_standing`); err != nil {
			return err
		}
		insert := func(key instance, since, run time.Time, cleared sql.NullInt64, detail string) error {
			var first sql.NullInt64
			if !run.Equal(since) {
				first = sql.NullInt64{Int64: store.EncodeTime(run), Valid: true}
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO alarm_standing
				(kind, domain, entry, since, run, cleared, detail) VALUES (?, ?, ?, ?, ?, ?, ?)`,
				string(key.kind), key.domain, key.entry, store.EncodeTime(since), first, cleared, detail)
			return err
		}
		for key, was := range t.firing {
			if !was.told {
				continue
			}
			if err := insert(key, was.since, was.run, sql.NullInt64{}, was.detail); err != nil {
				return err
			}
		}
		for key, l := range t.lapsed {
			if err := insert(key, l.run, l.run, sql.NullInt64{Int64: store.EncodeTime(l.cleared), Valid: true}, ""); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.logger.WarnContext(ctx, "alarm_standing_unkept", "error", err.Error(),
			"detail", "the alarms up now could not be kept, so a restart before the next "+
				"change raises the ones still up again")
	}
}

// attrs is a transition line's attributes: the alarm, its log or entry if
// any, and the rest.
func (i instance) attrs(rest ...any) []any {
	out := []any{"alarm", string(i.kind)}
	if i.domain != "" {
		out = append(out, "domain", i.domain)
	}
	if i.entry != "" {
		out = append(out, "entry", i.entry)
	}
	return append(out, rest...)
}

// compareInstances orders instances by kind, log and entry, so one
// observation's clears are logged in a stable order.
func compareInstances(a, b instance) int {
	if c := cmp.Compare(a.kind, b.kind); c != 0 {
		return c
	}
	if c := cmp.Compare(a.domain, b.domain); c != 0 {
		return c
	}
	return cmp.Compare(a.entry, b.entry)
}

// Latest is the alarms the latest evaluation found, in the table's order, and
// nil before any evaluation has run. The Models page reads its model kinds
// here rather than judging the thresholds again, so it cannot disagree with
// the health count, the gauge and the log lines.
func (t *Tracker) Latest() []Alarm {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.latest)
}

// Standing reports the kinds the latest evaluation found firing, the
// LONGEST-STANDING first, and false before any evaluation has run.
//
// It feeds the health envelope, which carries a count and ONE name: the
// condition unanswered longest. Not the table's order, which ranks nothing; it
// only breaks a tie among alarms raised by one evaluation. ONE ENTRY PER KIND
// however many logs it stands on, as the gauge counts.
//
// FALSE IS NOT "NONE FIRING": before the table is evaluated (mid-boot, or no
// state log), an empty list would tell a health card it is healthy.
func (t *Tracker) Standing() ([]Kind, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.said.kinds), t.observed
}

// Marks is what [Tracker.Standing] says of this node, for its presence heartbeat
// ([coord.NodeStatus]) every peer reads: each kind with its start (its oldest instance's
// run's first raise) and whether it has settled, and each that cleared within
// [ExplainsFor] and stands nowhere here. ONE COMPUTATION BEHIND BOTH, so the heartbeat
// cannot name a different set, or a different longest-standing alarm, from the same node's
// health card.
//
// NONE ABOUT A MODEL OR A TOOL SERVER ([AboutOf]), which every data node judges alike and
// the node has no part in: its status record names each ([Tracker.Runs]).
func (t *Tracker) Marks() (marks []coord.AlarmMark, lapsed []coord.AlarmLapse, evaluated bool) {
	t.mu.Lock()
	said, observed := t.said, t.observed
	t.mu.Unlock()
	if !observed {
		return nil, nil, false
	}
	marks = make([]coord.AlarmMark, 0, len(said.kinds))
	for _, kind := range said.kinds {
		if AboutOf(kind) == "" {
			marks = append(marks, coord.AlarmMark{Kind: string(kind), Since: spokenSince(said.since[kind]),
				Settled: said.settled[kind]})
		}
	}
	for _, kind := range said.lapsed {
		if AboutOf(kind) == "" {
			lapsed = append(lapsed, coord.AlarmLapse{Kind: string(kind), Settled: said.settled[kind]})
		}
	}
	return marks, lapsed, true
}

// Runs is each per-entry alarm ([PerEntryKinds]) the latest evaluation left standing or
// only just cleared, by its entry, and nil before one has run: what [Tracker.Marks] leaves
// out, for the node's status record.
func (t *Tracker) Runs() *coord.AlarmRuns {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.observed {
		return nil
	}
	return &coord.AlarmRuns{Runs: slices.Clone(t.said.entries)}
}

// spokenSince is an instant as the node tells others of it: to the second, so that every
// reader of one alarm has one instant for it, whichever node it asked and however often that
// one has restarted.
func spokenSince(at time.Time) time.Time { return at.UTC().Truncate(time.Second) }

// stood is what the latest evaluation left standing, by kind.
type stood struct {
	// kinds is each kind firing, the longest-standing first, and since when each
	// began: its OLDEST instance's run, so neither a log joining it nor a raise
	// inside the relapse window makes it newer.
	kinds []Kind
	since map[Kind]time.Time
	// lapsed is each kind that has cleared within [ExplainsFor] and fires on no
	// instance, sorted.
	lapsed []Kind
	// settled is each kind a run of has [lasted] on any instance, one that cleared
	// inside the relapse window included: a condition that moves from one log to the
	// next, or comes and goes, is one that stays.
	settled map[Kind]bool
	// entries is each per-entry instance's own run, in [coord.CompareAlarmRuns]' order.
	entries []coord.AlarmRun
}

// stands is what an evaluation at now leaves standing, order being the kinds it
// found up, in the table's order.
//
// JUDGED BY THE EVALUATION AND NEVER BY WHOEVER ASKS: the heartbeat, the health card
// and the atlas ask at any moment and from any goroutine, and all of them read one
// verdict. It is at most an [AlarmInterval] old, short beside [SettledAfter].
func (t *Tracker) stands(order []Kind, now time.Time) stood {
	out := stood{since: make(map[Kind]time.Time, len(order)), settled: map[Kind]bool{}, kinds: order}
	for key, f := range t.firing {
		if at, seen := out.since[key.kind]; !seen || f.run.Before(at) {
			out.since[key.kind] = f.run
		}
		stays := lasted(key.kind, f.run, now)
		if stays {
			out.settled[key.kind] = true
		}
		if key.entry != "" {
			out.entries = append(out.entries, coord.AlarmRun{Kind: string(key.kind), Entry: key.entry,
				Since: spokenSince(f.run), Stands: true, Settled: stays})
		}
	}
	for key, l := range t.lapsed {
		ago := now.Sub(l.cleared)
		if ago < RelapseWindow && lasted(key.kind, l.run, l.cleared) {
			out.settled[key.kind] = true
			if key.entry != "" {
				out.entries = append(out.entries, coord.AlarmRun{Kind: string(key.kind), Entry: key.entry,
					Since: spokenSince(l.run), Settled: true})
			}
		}
		if ago < ExplainsFor && !slices.Contains(order, key.kind) && !slices.Contains(out.lapsed, key.kind) {
			out.lapsed = append(out.lapsed, key.kind)
		}
	}
	slices.Sort(out.lapsed)
	slices.SortFunc(out.entries, coord.CompareAlarmRuns)
	slices.SortStableFunc(out.kinds, func(a, b Kind) int {
		return out.since[a].Compare(out.since[b])
	})
	return out
}

// lasted reports whether a run of kind from from until until is a condition that
// stays: it stood for [SettledAfter], or nothing but a person ends it.
func lasted(kind Kind, from, until time.Time) bool {
	return Halts(kind) || until.Sub(from) >= SettledAfter
}

// Firing reports how long each kind up has been up: its longest instance's
// run. The age tells "started four minutes ago" from "started on Tuesday",
// which the alarm itself does not carry.
func (t *Tracker) Firing() map[Kind]time.Duration {
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make(map[Kind]time.Duration, len(t.firing))
	for key, f := range t.firing {
		out[key.kind] = max(out[key.kind], now.Sub(f.run))
	}
	return out
}
