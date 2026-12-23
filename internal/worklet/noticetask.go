package worklet

import (
	"context"
	"database/sql"
	"fmt"
)

// NoticeTask is the task a notice is about AS IT STANDS when the inbox is
// read, beside a notice that says what happened then: what the task is called
// now, and whether it still asks its reader anything, which a task finished,
// removed or handed to somebody else since does not.
type NoticeTask struct {
	Title       string      `json:"title" untrusted:"name"`
	Status      Status      `json:"status"`
	StatusGroup StatusGroup `json:"status_group"`
	Assignee    string      `json:"assignee,omitempty"`

	// Removed says the task is in the trash.
	Removed bool `json:"removed"`
}

// NoticeMoves is what a notice's change moved of its task's status and of who
// holds it: whether the task came to its reader, ended or was taken up again,
// which the notice's kind leaves open, since a write that moved both is filed
// under one.
type NoticeMoves struct {
	// StatusFrom and StatusTo are empty where the status did not move, and
	// StatusFrom alone on a creation.
	StatusFrom Status `json:"status_from,omitempty"`
	StatusTo   Status `json:"status_to,omitempty"`

	// Assignee is who the task was handed to.
	Assignee string `json:"assignee,omitempty"`
}

// noticeTasksStatement reads the tasks a page of notices is about, its ids
// one JSON array, each sought by its key as [askViewsStatement] seeks its
// comments.
const noticeTasksStatement = `
	SELECT id, title, status, status_group, assignee, removed_at IS NOT NULL
	  FROM tracker_tasks
	 WHERE id IN (SELECT CAST(value AS TEXT) FROM json_each(?))`

// readNoticeTasks reads the tasks of ids as they stand, by id. A task deleted
// permanently has no row and is absent.
func readNoticeTasks(ctx context.Context, tx *sql.Tx, ids []string) (
	map[string]*NoticeTask, error) {

	out := make(map[string]*NoticeTask, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := tx.QueryContext(ctx, noticeTasksStatement, idList(ids))
	if err != nil {
		return nil, fmt.Errorf("worklet: read the tasks an inbox page is about: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		task := &NoticeTask{}
		if err := rows.Scan(&id, &task.Title, &task.Status, &task.StatusGroup,
			&task.Assignee, &task.Removed); err != nil {

			return nil, fmt.Errorf("worklet: scan a task an inbox page is about: %w", err)
		}
		out[id] = task
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("worklet: read the tasks an inbox page is about: %w", err)
	}
	return out, nil
}

// repliesToStatement reads which of a page's comments reply in a thread its
// reader had written in, the thread as [threadParticipants] reads one: the
// comment replied to, or the one that itself replies to. A SEEK EACH for the
// thread's first comment and for the replies before this one, never a read of
// everything said on the task (TestTheRepliesAPageHoldsAreSought).
const repliesToStatement = `
	SELECT c.id
	  FROM tracker_comments c
	  JOIN tracker_comments p ON p.id = c.reply_to
	 WHERE c.id IN (SELECT CAST(value AS TEXT) FROM json_each(?))
	   AND (EXISTS (SELECT 1 FROM tracker_comments f
	                 WHERE f.id = COALESCE(NULLIF(p.reply_to, ''), p.id)
	                   AND f.author = ? AND f.removed = 0)
	     OR EXISTS (SELECT 1 FROM tracker_comments e
	                 WHERE e.task_id = c.task_id
	                   AND e.reply_to = COALESCE(NULLIF(p.reply_to, ''), p.id)
	                   AND e.created_at < c.created_at
	                   AND e.author = ? AND e.removed = 0))`

// readRepliesTo reads which of comments reply to handle ([repliesToStatement]).
func readRepliesTo(ctx context.Context, tx *sql.Tx, handle string, comments []string) (
	map[string]bool, error) {

	out := map[string]bool{}
	if len(comments) == 0 {
		return out, nil
	}
	rows, err := tx.QueryContext(ctx, repliesToStatement, idList(comments), handle, handle)
	if err != nil {
		return nil, fmt.Errorf("worklet: read which comments reply to %s: %w", handle, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("worklet: scan a reply to %s: %w", handle, err)
		}
		out[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("worklet: read which comments reply to %s: %w", handle, err)
	}
	return out, nil
}
