package worklet

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// PatternsQuery is the window a [Reader.WorkPatterns] read covers.
type PatternsQuery struct {
	Since, Until time.Time
	Level        statelog.ReadLevel
	// Reviewers are the agent seats whose held reviews are read; one with no
	// turn by its holder since QuietSince is idle.
	Reviewers  []string
	QuietSince time.Time
	// People are the persons whose notices in the window are counted.
	People []string
	// Agents are the agent seats whose open work is read as work an agent holds.
	Agents []string
}

// NoticeLoad is how many notices one person was sent in the window, and how
// many of them asked something of them.
type NoticeLoad struct {
	Handle    string `json:"handle"`
	Notices   int    `json:"notices"`
	Addressed int    `json:"addressed"`
}

// IdleReview is an item in review its agent holder has taken no turn on, and
// whom the review waits on.
type IdleReview struct {
	Task   string    `json:"task"`
	Key    string    `json:"key"`
	Holder string    `json:"holder"`
	Since  time.Time `json:"since"`

	// SubmittedBy is who moved it into review: the holder itself on one it
	// submitted, which nobody reviews unless it asked somebody.
	SubmittedBy string `json:"submitted_by,omitempty"`
	// WaitsOn is whom the holder's open questions on it are put to, sorted:
	// a review put to a person waits on their answer, not on the holder.
	WaitsOn []string `json:"waits_on,omitempty"`
}

// WaitsOnNobody reports a review its holder submitted itself with no question
// open on it: nobody holds the review.
func (r IdleReview) WaitsOnNobody() bool { return r.SubmittedBy == r.Holder && len(r.WaitsOn) == 0 }

// MaxPatternExamples bounds the records a pattern names as its evidence.
const MaxPatternExamples = 5

// WorkPatterns is what the company's comments and answers did in a window,
// read from the records alone, for the advisor's engine findings.
type WorkPatterns struct {
	// AgentComments counts every comment an agent wrote.
	AgentComments int `json:"agent_comments"`
	// Named are the seats an agent's comment that asked nothing named, each
	// with how many such notices it was sent and how many obliged an answer.
	Named []NamedWithoutAsk `json:"named"`
	// Answers counts a person's answers to an agent's question; Superseded
	// those whose asker had asked the same person again on the item first,
	// and Moot those given after the item finished.
	Answers    int      `json:"answers"`
	Superseded int      `json:"superseded"`
	Moot       int      `json:"moot"`
	Overtaken  []string `json:"overtaken"`
	// Decisions tallies, per person and asking agent, the decisions the
	// person answered with a choice and how many chose the recommended one.
	Decisions []DecisionTally `json:"decisions"`
	// IdleReviews are the reviewers' items in review idle since QuietSince.
	IdleReviews []IdleReview `json:"idle_reviews"`
	// Notices are the people's notice loads, in the order they were asked for.
	Notices []NoticeLoad `json:"notices"`
	// Settled are the changes tasks waited on that settled in the window,
	// by where the engine learned it ([ChangeSettlement.Source]).
	Settled []ChangeSettles `json:"settled"`
	// Open is where the company's open work sits now.
	Open OpenWork `json:"open"`
}

// DecisionTally is one person's choices on one agent's decisions.
type DecisionTally struct {
	Person      string `json:"person"`
	Asker       string `json:"asker"`
	Decided     int    `json:"decided"`
	Recommended int    `json:"recommended"`
}

// NamedWithoutAsk is one seat agents' comments named without a question.
type NamedWithoutAsk struct {
	Handle string `json:"handle"`
	// Told counts the notices; Asked those whose author said the comment asks;
	// Woken those that obliged an answer though its author said it asks nothing.
	// A notice whose comment stated nothing is neither.
	Told  int `json:"told"`
	Asked int `json:"asked"`
	Woken int `json:"woken"`
	// Requested counts, of a person's notices, the comments that asked them
	// for something without an ask ([RequestedWithoutAsk]), whatever else
	// they put their question to.
	Requested int `json:"requested"`
	// Comments, WokenComments and RequestedComments are at most five of
	// each, by id.
	Comments          []string `json:"comments"`
	WokenComments     []string `json:"woken_comments"`
	RequestedComments []string `json:"requested_comments"`
}

// WorkPatterns reads q's window of comments and answers.
func (r *Reader) WorkPatterns(ctx context.Context, q PatternsQuery) (WorkPatterns, error) {
	if q.Level == "" || !q.Since.Before(q.Until) || q.QuietSince.After(q.Until) {
		return WorkPatterns{}, invalid("a patterns read names a level, a window that ends "+
			"after it starts and a quiet instant inside it, not %q from %s to %s, quiet since %s",
			q.Level, q.Since, q.Until, q.QuietSince)
	}
	var out WorkPatterns
	_, err := r.log.Read(ctx, statelog.Query{
		Level: q.Level,
		Scope: statelog.ScopeSet{Paths: []string{pathDomain}}.Normalised(),
		Set:   true,
	}, func(tx *sql.Tx) error {
		since, until := store.EncodeTime(q.Since), store.EncodeTime(q.Until)
		if err := readNamedWithoutAsk(ctx, tx, since, until, q.People, &out); err != nil {
			return err
		}
		if err := readAnswers(ctx, tx, since, until, &out); err != nil {
			return err
		}
		if err := readIdleReviews(ctx, tx, q.Reviewers, q.QuietSince, &out); err != nil {
			return err
		}
		if err := readChangeSettles(ctx, tx, since, until, &out); err != nil {
			return err
		}
		if err := readOpenWork(ctx, tx, q.Agents, q.People, &out.Open); err != nil {
			return err
		}
		return readNoticeLoads(ctx, tx, q.People, since, until, &out)
	})
	return out, err
}

// patternNamedStatement is every agent comment in the window, with each
// mention notice it sent and its author's statement of whether it asks.
const patternNamedStatement = `SELECT c.id, c.ask, n.recipient, n.addressed, n.asks
FROM tracker_comments c
LEFT JOIN tracker_notifications n ON n.record_id = c.record_id AND n.reason = 'mention'
WHERE c.author_kind = 'agent' AND c.created_at >= ? AND c.created_at < ? AND c.removed = 0
ORDER BY c.created_at, c.id`

func readNamedWithoutAsk(ctx context.Context, tx *sql.Tx, since, until int64, people []string,
	out *WorkPatterns) error {

	rows, err := tx.QueryContext(ctx, patternNamedStatement, since, until)
	if err != nil {
		return fmt.Errorf("worklet: read the window's agent comments: %w", err)
	}
	person := func(handle string) bool { return slices.Contains(people, handle) }
	byHandle := map[string]*NamedWithoutAsk{}
	entry := func(handle string) *NamedWithoutAsk {
		named := byHandle[handle]
		if named == nil {
			named = &NamedWithoutAsk{Handle: handle, Comments: []string{},
				WokenComments: []string{}, RequestedComments: []string{}}
			byHandle[handle] = named
		}
		return named
	}
	last := ""
	for rows.Next() {
		var id, ask string
		var recipient sql.NullString
		var addressed, asks sql.NullBool
		if err := rows.Scan(&id, &ask, &recipient, &addressed, &asks); err != nil {
			_ = rows.Close()
			return fmt.Errorf("worklet: scan an agent comment: %w", err)
		}
		if id != last {
			out.AgentComments++
			last = id
		}
		if !recipient.Valid {
			continue
		}
		// THE TOOL'S OWN PREDICATE, so what it refuses and what this
		// counts are one set; an unknown statement is no request.
		var stated *bool
		if asks.Valid {
			stated = &asks.Bool
		}
		if len(RequestedWithoutAsk(true, stated, ask, []string{recipient.String}, person)) > 0 {
			named := entry(recipient.String)
			named.Requested++
			if len(named.RequestedComments) < MaxPatternExamples {
				named.RequestedComments = append(named.RequestedComments, id)
			}
		}
		if ask != "" {
			continue
		}
		named := entry(recipient.String)
		named.Told++
		switch {
		case !asks.Valid:
			// No statement: unknown, so neither.
		case asks.Bool:
			named.Asked++
		case addressed.Bool:
			named.Woken++
			if len(named.WokenComments) < MaxPatternExamples {
				named.WokenComments = append(named.WokenComments, id)
			}
		}
		if len(named.Comments) < MaxPatternExamples {
			named.Comments = append(named.Comments, id)
		}
	}
	if err := closeRows(rows); err != nil {
		return fmt.Errorf("worklet: read the window's agent comments: %w", err)
	}
	out.Named = make([]NamedWithoutAsk, 0, len(byHandle))
	for _, named := range byHandle {
		out.Named = append(out.Named, *named)
	}
	slices.SortFunc(out.Named, func(a, b NamedWithoutAsk) int { return cmp.Compare(a.Handle, b.Handle) })
	return nil
}

// patternAnswersStatement is every person's answer in the window to an agent's
// question, with whether the question carried a decision, its recommendation,
// the answer's choice, whether the item had finished first and whether the
// asker had asked the same person again on it, still open when this answer came.
const patternAnswersStatement = `SELECT a.id, a.author, r.author,
	json_type(a.document, '$.decision') = 'object',
	COALESCE(json_extract(a.document, '$.decision.recommended'), ''),
	COALESCE(json_extract(r.document, '$.choice'), ''),
	t.finished_at IS NOT NULL AND t.finished_at <= r.created_at,
	EXISTS (SELECT 1 FROM tracker_comments b
		WHERE b.task_id = a.task_id AND b.author = a.author AND b.ask = a.ask
		AND b.removed = 0 AND b.created_at > a.created_at AND b.created_at < r.created_at
		AND NOT EXISTS (SELECT 1 FROM tracker_comments ba
			WHERE ba.id = b.answered_by AND ba.created_at <= r.created_at))
FROM tracker_comments r
JOIN tracker_comments a ON a.id = r.answers
JOIN tracker_tasks t ON t.id = a.task_id
WHERE r.author_kind IN ('human', 'operator') AND r.created_at >= ? AND r.created_at < ?
	AND r.removed = 0 AND a.author_kind = 'agent' AND a.ask <> ''
ORDER BY r.created_at, r.id`

func readAnswers(ctx context.Context, tx *sql.Tx, since, until int64, out *WorkPatterns) error {
	rows, err := tx.QueryContext(ctx, patternAnswersStatement, since, until)
	if err != nil {
		return fmt.Errorf("worklet: read the window's answers: %w", err)
	}
	out.Overtaken = []string{}
	tallies := map[[2]string]*DecisionTally{}
	for rows.Next() {
		var ask, asker, person, recommended, choice string
		var decided sql.NullBool
		var moot, superseded bool
		if err := rows.Scan(&ask, &asker, &person, &decided, &recommended, &choice,
			&moot, &superseded); err != nil {
			_ = rows.Close()
			return fmt.Errorf("worklet: scan an answer: %w", err)
		}
		if decided.Bool && choice != "" {
			tallyDecision(tallies, asker, person, choice == recommended)
		}
		out.Answers++
		switch {
		case moot:
			out.Moot++
		case superseded:
			out.Superseded++
		default:
			continue
		}
		if len(out.Overtaken) < MaxPatternExamples {
			out.Overtaken = append(out.Overtaken, ask)
		}
	}
	if err := closeRows(rows); err != nil {
		return fmt.Errorf("worklet: read the window's answers: %w", err)
	}
	out.Decisions = []DecisionTally{}
	for _, key := range slices.SortedFunc(maps.Keys(tallies), func(a, b [2]string) int {
		return cmp.Or(cmp.Compare(a[0], b[0]), cmp.Compare(a[1], b[1]))
	}) {
		out.Decisions = append(out.Decisions, *tallies[key])
	}
	return nil
}

// tallyDecision counts one answer that chose an option of a decision, and
// whether the choice was the asker's recommendation.
func tallyDecision(tallies map[[2]string]*DecisionTally, asker, person string, recommended bool) {
	key := [2]string{person, asker}
	t, ok := tallies[key]
	if !ok {
		t = &DecisionTally{Person: person, Asker: asker}
		tallies[key] = t
	}
	t.Decided++
	if recommended {
		t.Recommended++
	}
}

// patternIdleReviewsStatement is every item in review one reviewer holds, in
// review since before the quiet instant, with no turn by its holder since then.
const patternIdleReviewsStatement = `SELECT t.id, t.key, t.assignee, t.status_entered_at
FROM tracker_tasks t
WHERE t.assignee = ? AND t.status_group = ?
	AND t.status = 'in_review' AND t.removed_at IS NULL AND t.status_entered_at < ?
	AND NOT EXISTS (SELECT 1 FROM tracker_turns u
		WHERE u.task_id = t.id AND u.effective_at >= ? AND u.seat = t.assignee)
ORDER BY t.status_entered_at, t.id`

func readIdleReviews(ctx context.Context, tx *sql.Tx, reviewers []string, quiet time.Time,
	out *WorkPatterns) error {
	out.IdleReviews = []IdleReview{}
	for _, reviewer := range reviewers {
		if err := readIdleReviewsOf(ctx, tx, reviewer, quiet, out); err != nil {
			return err
		}
	}
	return nil
}

// readIdleReviewsOf reads one reviewer's idle reviews, a seek of its own queue,
// leaving out one it was handed after the quiet instant: its wait starts then.
func readIdleReviewsOf(ctx context.Context, tx *sql.Tx, reviewer string, quiet time.Time,
	out *WorkPatterns) error {
	at := store.EncodeTime(quiet)
	rows, err := tx.QueryContext(ctx, patternIdleReviewsStatement, reviewer,
		string(StatusInReview.Group()), at, at)
	if err != nil {
		return fmt.Errorf("worklet: read %s's idle reviews: %w", reviewer, err)
	}
	var candidates []IdleReview
	for rows.Next() {
		var r IdleReview
		var since int64
		if err := rows.Scan(&r.Task, &r.Key, &r.Holder, &since); err != nil {
			_ = rows.Close()
			return fmt.Errorf("worklet: scan an idle review: %w", err)
		}
		r.Since = store.DecodeTime(since)
		candidates = append(candidates, r)
	}
	if err := closeRows(rows); err != nil {
		return fmt.Errorf("worklet: read %s's idle reviews: %w", reviewer, err)
	}
	for _, r := range candidates {
		handed, ok, err := readHandedOver(ctx, tx, r.Task)
		switch {
		case err != nil:
			return err
		case ok && !handed.Before(quiet):
			continue
		case ok && handed.After(r.Since):
			r.Since = handed
		}
		if r.SubmittedBy, r.WaitsOn, err = readReviewWaits(ctx, tx, r.Task, r.Holder); err != nil {
			return err
		}
		out.IdleReviews = append(out.IdleReviews, r)
	}
	return nil
}

// reviewAsksStatement is whom one holder's open questions on one item are put
// to, a seek of the open asks' (task_id, ask) index.
const reviewAsksStatement = `SELECT DISTINCT c.ask FROM tracker_comments c
	WHERE c.task_id = ? AND c.author = ? AND c.ask <> '' AND c.resolved = 0
	  AND c.answered_by IS NULL AND c.removed = 0 AND c.overtaken = ''
	ORDER BY c.ask`

// readReviewWaits is who moved one item into review, and whom its holder's
// open questions on it are put to.
func readReviewWaits(ctx context.Context, tx *sql.Tx, task, holder string) (string, []string, error) {
	var submitter string
	err := tx.QueryRowContext(ctx, readyReviewArm, task).Scan(new(string), &submitter)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", nil, fmt.Errorf("worklet: read who moved %s into review: %w", task, err)
	}
	rows, err := tx.QueryContext(ctx, reviewAsksStatement, task, holder)
	if err != nil {
		return "", nil, fmt.Errorf("worklet: read whom %s's review waits on: %w", task, err)
	}
	var asked []string
	for rows.Next() {
		var handle string
		if err := rows.Scan(&handle); err != nil {
			_ = rows.Close()
			return "", nil, fmt.Errorf("worklet: read whom %s's review waits on: %w", task, err)
		}
		asked = append(asked, handle)
	}
	if err := closeRows(rows); err != nil {
		return "", nil, fmt.Errorf("worklet: read whom %s's review waits on: %w", task, err)
	}
	return submitter, asked, nil
}

// patternNoticesStatement is one person's notices in the window, a range of
// tracker_notifications_load_idx that covers it (replicated 0157).
const patternNoticesStatement = `SELECT COUNT(*), COALESCE(SUM(addressed), 0)
FROM tracker_notifications
WHERE recipient = ? AND created_at >= ? AND created_at < ?`

func readNoticeLoads(ctx context.Context, tx *sql.Tx, people []string, since, until int64, out *WorkPatterns) error {
	out.Notices = make([]NoticeLoad, 0, len(people))
	for _, handle := range people {
		load := NoticeLoad{Handle: handle}
		if err := tx.QueryRowContext(ctx, patternNoticesStatement, handle, since, until).Scan(
			&load.Notices, &load.Addressed); err != nil {
			return fmt.Errorf("worklet: count %s's notices: %w", handle, err)
		}
		out.Notices = append(out.Notices, load)
	}
	return nil
}

// ChangeSettles is how many changes at one code host one source settled in the
// window, and when the newest settled.
type ChangeSettles struct {
	Host   string    `json:"host"` // the company's connection to it
	Source string    `json:"source"`
	Count  int       `json:"count"`
	Newest time.Time `json:"newest"`
}

// changeSettlesStatement counts the window's settled changes by host and
// source: a range of the dependency key, which a change's URL begins, both
// read off its task's record of the settle.
const changeSettlesStatement = `
	SELECT COALESCE(json_extract(t.document, '$.changes."' || d.blocker_id || '".host'), ''),
	       COALESCE(json_extract(t.document, '$.changes."' || d.blocker_id || '".source'), ''),
	       COUNT(*), MAX(d.cleared_at)
	  FROM tracker_task_deps d JOIN tracker_tasks t ON t.id = d.task_id
	 WHERE d.blocker_id > 'http' AND d.blocker_id < 'httq'
	   AND d.cleared_at >= ? AND d.cleared_at < ?
	 GROUP BY 1, 2 ORDER BY 1, 2`

func readChangeSettles(ctx context.Context, tx *sql.Tx, since, until int64, out *WorkPatterns) error {
	rows, err := tx.QueryContext(ctx, changeSettlesStatement, since, until)
	if err != nil {
		return fmt.Errorf("worklet: read the settled changes: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var s ChangeSettles
		var newest int64
		if err := rows.Scan(&s.Host, &s.Source, &s.Count, &newest); err != nil {
			return fmt.Errorf("worklet: read the settled changes: %w", err)
		}
		s.Newest = store.DecodeTime(newest)
		out.Settled = append(out.Settled, s)
	}
	return rows.Err()
}
