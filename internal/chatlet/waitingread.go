package chatlet

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// MaxWaitingPlaces is the most places one [Reader.Waiting] read answers: more
// than anybody is told of one by one, and its excerpts well within an answer.
const MaxWaitingPlaces = 100

// WaitingQuery asks where something waits on the reader.
type WaitingQuery struct {
	// Marks is the reader's own record. One that could not be read
	// ([ReaderMarks.Known]) is refused: what waits cannot be told without it.
	Marks ReaderMarks
}

// WaitingMessage is one place something waits on the reader in, with the
// newest message waiting there: what telling them of it says and opens.
type WaitingMessage struct {
	Waiting

	ChannelName string `json:"channel_name,omitempty"`
	ChannelKind Kind   `json:"channel_kind"`

	// Participants are the handles in a DIRECT conversation, which has no
	// name to say.
	Participants []string `json:"participants,omitempty"`

	MessageID  string     `json:"message_id"`
	Author     string     `json:"author"`
	AuthorKind AuthorKind `json:"author_kind"`
	Excerpt    string     `json:"excerpt,omitempty" untrusted:"fence"`

	// At is when it came to wait: when the reader was named in it, which an
	// edit can do long after it was said, or else when it was said.
	At time.Time `json:"at"`
}

// WaitingMessages are the places something waits on the reader in, the one
// with the newest message first.
type WaitingMessages struct {
	Served

	Places []WaitingMessage `json:"places"`

	// Truncated says something may wait in places the answer leaves out:
	// past [MaxWaitingPlaces], or in rooms past the ones a count reads.
	Truncated bool `json:"truncated"`
}

// Waiting answers each place something waits on the reader in and the newest
// message waiting there, by the one rule every badge counts by ([waiting]).
//
// ITS OWN READ, not the rail's: the rail is drawn on every live frame and
// draws a figure, where this names the message, for a caller about to tell
// somebody of it.
func (r *Reader) Waiting(ctx context.Context, viewer string, q WaitingQuery,
	fresh statelog.Freshness) (WaitingMessages, error) {

	who, err := viewerOf(viewer)
	if err != nil {
		return WaitingMessages{}, err
	}
	if fresh.Level == "" {
		return WaitingMessages{}, errNoLevel("a read of what waits")
	}
	if !q.Marks.Known {
		return WaitingMessages{}, invalid("marks", "what waits cannot be told while the "+
			"read state cannot be read")
	}
	out := WaitingMessages{Places: []WaitingMessage{}}
	answer, err := r.log.Read(ctx, fresh.Query(ReadScope(""), true),
		func(tx *sql.Tx) error {
			//nolint:govet // shadow: `x, err := f()` declares x too; see .golangci.yml
			t, err := waiting(ctx, tx, who, q.Marks, nil)
			if err != nil {
				return err
			}
			places := t.newestFirst()
			if len(places) > MaxWaitingPlaces {
				places, out.Truncated = places[:MaxWaitingPlaces], true
			}
			out.Truncated = out.Truncated || t.cut
			messages, err := readWaitingMessages(ctx, tx, who, places)
			if err != nil {
				return err
			}
			held := statelog.RowsOf(ctx)
			for _, m := range messages {
				if !held.TakeEncoded(m) {
					out.Truncated = true
					break
				}
				out.Places = append(out.Places, m)
			}
			return nil
		})
	if err != nil {
		return WaitingMessages{}, err
	}
	out.Served = servedFrom(answer)
	return out, nil
}

// waitingPlace is one place of a tally with its newest message.
type waitingPlace struct {
	Waiting
	newest waitMessage
}

// newestFirst is the tally's places, the one with the newest message first.
func (t tally) newestFirst() []waitingPlace {
	out := make([]waitingPlace, 0, len(t.places))
	for _, w := range t.list() {
		out = append(out, waitingPlace{Waiting: w, newest: t.newest[waitPlace{w.ChannelID, w.RootID}]})
	}
	slices.SortStableFunc(out, func(a, b waitingPlace) int {
		return cmp.Or(cmp.Compare(b.newest.at, a.newest.at), cmp.Compare(b.newest.id, a.newest.id))
	})
	return out
}

// waitingMessagesStatement reads n messages with their rooms, each sought by
// its id.
func waitingMessagesStatement(n int) string {
	return `
	SELECT m.id, c.name, c.kind, m.author_handle, m.author_kind, m.body
	  FROM chat_messages m
	  JOIN chat_channels c ON c.id = m.channel_id
	 WHERE m.id IN (` + placeholders(n) + `)`
}

// readWaitingMessages reads the newest message of each place, in their order.
func readWaitingMessages(ctx context.Context, tx *sql.Tx, who string,
	places []waitingPlace) ([]WaitingMessage, error) {

	if len(places) == 0 {
		return nil, nil
	}
	ids := make([]any, 0, len(places))
	for _, p := range places {
		ids = append(ids, p.newest.id)
	}
	rows, err := tx.QueryContext(ctx, waitingMessagesStatement(len(ids)), ids...)
	if err != nil {
		return nil, fmt.Errorf("chatlet: read the messages waiting on %s: %w", who, err)
	}
	defer func() { _ = rows.Close() }()
	said := make(map[string]WaitingMessage, len(places))
	for rows.Next() {
		var (
			m    WaitingMessage
			body string
		)
		if err := rows.Scan(&m.MessageID, &m.ChannelName, &m.ChannelKind, &m.Author,
			&m.AuthorKind, &body); err != nil {
			return nil, fmt.Errorf("chatlet: scan a message waiting on %s: %w", who, err)
		}
		m.Excerpt = Excerpt(body)
		said[m.MessageID] = m
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("chatlet: read the messages waiting on %s: %w", who, err)
	}
	var direct []string
	out := make([]WaitingMessage, 0, len(places))
	for _, p := range places {
		m, ok := said[p.newest.id]
		if !ok {
			return nil, fmt.Errorf("chatlet: message %s waits on %s and has no row in its "+
				"own snapshot", p.newest.id, who)
		}
		m.Waiting, m.At = p.Waiting, store.DecodeTime(p.newest.at)
		if m.ChannelKind.Direct() {
			direct = append(direct, m.ChannelID)
		}
		out = append(out, m)
	}
	people, peopleErr := participantsOf(ctx, tx, direct)
	if peopleErr != nil {
		return nil, peopleErr
	}
	for i := range out {
		out[i].Participants = people[out[i].ChannelID]
	}
	return out, nil
}
