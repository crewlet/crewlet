package worklet

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/caveat"
)

// A PERSON MAY ANSWER AN ASK "NOT YET" (ADR-0122). The answer carries a
// [Deferral]: it closes the ask as deferred, and the same record sets the
// item's start to the deferral's date with the person's reason as its wait, so
// the item leaves its asker's ready work and is handed back once when the
// start passes. The person wrote this wait, so ADR-0122's rule that an agent's
// wait on a person is an ask still holds.

const (
	// MinDeferral is the nearest a deferral checks back: sooner is a reply.
	MinDeferral = time.Hour

	// MaxDeferral is the furthest: a quarter covers every outside wait the
	// integrations know (store review, DNS, account verification). Longer is
	// moving the item, not putting off a question.
	MaxDeferral = 90 * 24 * time.Hour

	// MaxDeferralsRunning is how many asks to one person on one item may be
	// deferred in a row: the next is refused, so a question is not parked by
	// reflex.
	MaxDeferralsRunning = 3

	// MaxDeferralReason is a deferral's reason, one line, leaving room in
	// [MaxWaitReason] for the words [DeferralWait] puts around it.
	MaxDeferralReason = 120

	// DefaultDeferralReason is the reason of a deferral that gave none.
	DefaultDeferralReason = "Not ready yet"
)

// Deferral is a person's "not yet, check back on Until" to an ask, on the
// comment answering it. Who and when are that comment's author and instant.
type Deferral struct {
	Until  time.Time `json:"until"`
	Reason string    `json:"reason" untrusted:"name"`
}

// DeferralWait is the item's wait reason a deferral by author sets.
func DeferralWait(author, reason string) string {
	return author + " asked to check back: " + reason
}

// DeferralWords is the answering comment's body: what its thread shows.
func DeferralWords(until time.Time, reason string, loc *time.Location) string {
	return "Not yet, check back on " + until.In(loc).Format("Mon 2 Jan 2006") + ": " + reason
}

// deferralsStatement is the asks put to one person on one task that are
// closed, newest first, with the comment that answered each: the run a new
// deferral would extend.
const deferralsStatement = `
	SELECT ans.document FROM tracker_comments c
	LEFT JOIN tracker_comments ans ON ans.id = c.answered_by
	WHERE c.task_id = ? AND c.ask = ? AND c.id <> ? AND c.removed = 0
	  AND (c.answered_by IS NOT NULL OR c.resolved = 1)
	ORDER BY c.created_at DESC, c.id DESC
	LIMIT ?`

// settleDeferral holds a new answer's deferral to its ask inside the decide
// snapshot at now, and sets the wait it promises on the patch: the start, and
// the reason in the person's words.
func (w *Writer) settleDeferral(ctx context.Context, tx *sql.Tx, task string, patch TaskPatch,
	now time.Time) (TaskPatch, error) {

	c := patch.Comment
	if c == nil || c.Deferral == nil {
		return patch, nil
	}
	d := c.Deferral
	ahead := d.Until.Sub(now)
	switch {
	case c.Answers == nil || *c.Answers == "":
		return patch, invalid("a deferral on task %s answers a question: name it with `answers`", task)
	case w.ActorKind != AuthorHuman:
		return patch, invalid("only a person answers a question \"not yet\", and %s is not one",
			w.Actor)
	case c.Choice != "" || c.Decision != nil || c.Ask != "":
		return patch, invalid("a deferral on task %s is an answer of its own: no `choice`, "+
			"`decision` or `ask` beside it", task)
	case patch.StartAt != nil || patch.ClearStart || patch.WaitReason != nil:
		return patch, invalid("a deferral on task %s sets the item's start and wait reason "+
			"itself: send neither beside it", task)
	case ahead < MinDeferral || ahead > MaxDeferral:
		return patch, invalidSaying(caveat.DeferralOutOfRange(), "a deferral on task %s checks "+
			"back between %s and %d days ahead, and %s is %s ahead", task, MinDeferral,
			int(MaxDeferral.Hours()/24), d.Until.UTC().Format(time.RFC3339), ahead.Round(time.Minute))
	case d.Reason == "" || len(d.Reason) > MaxDeferralReason || strings.ContainsAny(d.Reason, "\r\n"):
		return patch, invalid("a deferral's reason on task %s is one line of 1 to %d bytes",
			task, MaxDeferralReason)
	}
	ask, err := readAsk(ctx, tx, task, *c.Answers)
	if err != nil {
		return patch, err
	}
	run, err := deferralsRunning(ctx, tx, task, ask)
	if err != nil {
		return patch, err
	}
	if run >= MaxDeferralsRunning {
		return patch, invalidSaying(caveat.DeferredTooOften(MaxDeferralsRunning), "the last %d "+
			"questions to %s on task %s were each answered \"not yet\": answer this one, or move "+
			"the item", run, ask.asked, task)
	}
	wait := DeferralWait(c.Author, d.Reason)
	if len(wait) > MaxWaitReason {
		return patch, invalid("a deferral's reason on task %s is too long for its wait: at most "+
			"%d bytes with %q before it", task, MaxWaitReason-len(DeferralWait(c.Author, "")),
			DeferralWait(c.Author, ""))
	}
	until := d.Until
	patch.StartAt, patch.WaitReason = &until, &wait
	return patch, nil
}

// deferralsRunning is how many of the newest closed asks to ask's person on
// task were deferred in a row, up to [MaxDeferralsRunning]: an answer, or a
// withdrawal, ends the run.
func deferralsRunning(ctx context.Context, tx *sql.Tx, task string, ask openAsk) (int, error) {
	rows, err := tx.QueryContext(ctx, deferralsStatement, task, ask.asked, ask.id, MaxDeferralsRunning)
	if err != nil {
		return 0, fmt.Errorf("worklet: read the asks to %s deferred on %s: %w", ask.asked, task, err)
	}
	defer func() { _ = rows.Close() }()
	run := 0
	for rows.Next() {
		var document []byte
		if err := rows.Scan(&document); err != nil {
			return 0, fmt.Errorf("worklet: read the asks to %s deferred on %s: %w", ask.asked, task, err)
		}
		var answer Comment
		if len(document) == 0 {
			break
		}
		if err := json.Unmarshal(document, &answer); err != nil {
			return 0, fmt.Errorf("worklet: decode an answer to %s on %s: %w", ask.asked, task, err)
		}
		if answer.Deferral == nil {
			break
		}
		run++
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("worklet: read the asks to %s deferred on %s: %w", ask.asked, task, err)
	}
	return run, nil
}
