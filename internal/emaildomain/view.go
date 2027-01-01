package emaildomain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/objstore"
)

// view is the book as one transaction's rows hold it: what every decision reads
// ([book.View]).
type view struct {
	ctx context.Context
	tx  *sql.Tx
	// keys are the company's, nil where it has none and its book is empty ([Log.withoutKeys]).
	keys *Keys

	// read is every row this decision read, as the table holds it and with its words
	// opened: what a change of it is told from ([view.change]).
	read map[string]readRow
	// picked is what each question found. A decision asks some twice, such as what somebody
	// sent today, and a hundred rows take ten milliseconds in which nobody else decides.
	picked map[string][]book.Row
}

type readRow struct {
	row   Row
	words private
}

func newView(ctx context.Context, tx *sql.Tx, keys *Keys) *view {
	return &view{ctx: ctx, tx: tx, keys: keys, read: map[string]readRow{}, picked: map[string][]book.Row{}}
}

var _ book.View = (*view)(nil)

// Key is the keyed hash of a text. In a book without keys it is empty: nothing is found there.
func (v *view) Key(text string) string {
	if v.keys == nil {
		return ""
	}
	return v.keys.Hash(text)
}

// selectRows reads whole rows, and every statement below is it with a place to look.
var selectRows = `SELECT ` + names(new(Row).columns(), itself) + ` FROM email_messages `

// indexes is each column that rows are found by, as the table spells it, with its index.
var indexes = map[book.Column]struct{ name, index string }{
	book.ColumnThread:  {"thread", "email_messages_thread_idx"},
	book.ColumnAnswers: {"answers", "email_messages_answers_idx"},
	book.ColumnAgent:   {"agent_key", "email_messages_agent_idx"},
	book.ColumnSame:    {"same_key", "email_messages_same_idx"},
	book.ColumnWord:    {"word_key", "email_messages_word_idx"},
	book.ColumnMessage: {"message_key", "email_messages_message_idx"},
	book.ColumnReturn:  {"return_key", "email_messages_return_idx"},
	book.ColumnAddress: {"address_key", "email_messages_address_idx"},
	book.ColumnWriter:  {"writer_key", "email_messages_writer_idx"},
	book.ColumnDomain:  {"domain_key", "email_messages_domain_idx"},
	book.ColumnRef:     {"ref", "email_messages_ref_idx"},
}

// at is where the rows with one key in column are. It names the index and repeats its
// condition, without which the planner walks another.
func at(column book.Column) string {
	c, ok := indexes[column]
	if !ok {
		return `WHERE id = ?`
	}
	return `INDEXED BY ` + c.index + ` WHERE ` + c.name + ` = ? AND ` + c.name + ` != ''`
}

const pickedRows = ` AND at >= ? AND (? = '[]' OR kind IN (SELECT value FROM json_each(?)))
	AND (? = '[]' OR state IN (SELECT value FROM json_each(?)))
	AND (? = '[]' OR who IN (SELECT value FROM json_each(?)))` + newestFirst

// Rows are the rows p asks for, the newest first.
func (v *view) Rows(p book.Pick) ([]book.Row, error) {
	question := fmt.Sprintf("%+v", p)
	if _, asked := v.picked[question]; !asked {
		rows, err := v.pick(p)
		if err != nil {
			return nil, err
		}
		v.picked[question] = rows
	}
	return slices.Clone(v.picked[question]), nil
}

func (v *view) pick(p book.Pick) ([]book.Row, error) {
	if !p.Column.Valid() {
		return nil, fmt.Errorf("emaildomain: rows are not found by %q", p.Column)
	}
	if p.Key == "" {
		return nil, nil
	}
	kinds, err := list(p.Kinds)
	if err != nil {
		return nil, err
	}
	states, err := list(p.States)
	if err != nil {
		return nil, err
	}
	whos, err := list(p.Whos)
	if err != nil {
		return nil, err
	}
	return v.query(selectRows+at(p.Column)+pickedRows, p.Key, micros(p.Since), kinds, kinds, states, states, whos, whos, atMost(p.Most))
}

const dueRows = `INDEXED BY email_messages_due_idx WHERE due_at != 0 AND due_at > ? AND due_at <= ?
	AND state IN (SELECT value FROM json_each(?)) ORDER BY due_at, id LIMIT ? OFFSET ?`

// Due are the rows s asks for, the longest due first.
func (v *view) Due(s book.Span) ([]book.Row, error) {
	states, err := list(s.States)
	if err != nil {
		return nil, err
	}
	return v.query(selectRows+dueRows, micros(s.After), micros(s.Until), states, atMost(s.Most), s.Skip)
}

const heldRows = `SELECT agent_key, new, who, COUNT(*) FROM email_messages INDEXED BY email_messages_held_idx
	WHERE answer_by != 0 GROUP BY agent_key, new, who`

// Held is the places that are held, by agent and by who wrote.
func (v *view) Held() (held []book.Places, err error) {
	rows, err := v.tx.QueryContext(v.ctx, heldRows)
	if err != nil {
		return nil, fmt.Errorf("emaildomain: count the places held: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var p book.Places
		if err := rows.Scan(&p.Agent, &p.New, &p.Who, &p.Count); err != nil {
			return nil, fmt.Errorf("emaildomain: count the places held: %w", err)
		}
		held = append(held, p)
	}
	return held, rows.Err()
}

const countRows = `SELECT period, label, used FROM email_counts WHERE scope = ? AND counter = ? ORDER BY period`

// Counts are the numbers of one counter of one scope.
func (v *view) Counts(scope, counter string) ([]book.Count, error) {
	rows, err := v.tx.QueryContext(v.ctx, countRows, scope, counter)
	if err != nil {
		return nil, fmt.Errorf("emaildomain: read a count: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []book.Count
	for rows.Next() {
		n := book.Count{Scope: scope, Counter: counter}
		if err := rows.Scan(&n.Period, &n.Label, &n.Used); err != nil {
			return nil, fmt.Errorf("emaildomain: read a count: %w", err)
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

const blockedRow = `SELECT why FROM email_blocked WHERE address_key = ?`

// Blocked is why nobody writes first to the address with this key.
func (v *view) Blocked(address string) (why string, err error) {
	err = v.tx.QueryRowContext(v.ctx, blockedRow, address).Scan(&why)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("emaildomain: read whom nobody writes to first: %w", err)
	}
	return why, nil
}

// query reads rows, keeps them for [view.change] and opens their words.
func (v *view) query(statement string, args ...any) ([]book.Row, error) {
	found, err := v.stored(statement, args...)
	if err != nil {
		return nil, err
	}
	out := make([]book.Row, len(found))
	for i, row := range found {
		words, err := v.keys.opened(row)
		if err != nil {
			return nil, err
		}
		v.read[row.ID] = readRow{row: row, words: words}
		if out[i], err = joined(row, words); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// stored reads rows as the table holds them.
func (v *view) stored(statement string, args ...any) ([]Row, error) {
	rows, err := v.tx.QueryContext(v.ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("emaildomain: read emails: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Row
	for rows.Next() {
		var row Row
		if err := rows.Scan(places(row.columns())...); err != nil {
			return nil, fmt.Errorf("emaildomain: read an email: %w", err)
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// change is c as a record carries it, with file as the file of the rows it names one for.
//
// WHAT DID NOT MOVE STAYS OUT: a row whose words, keys and file are what this decision read
// goes as a step, and one that is no different goes not at all.
func (v *view) change(c book.Change, file *objstore.Object) (Change, error) {
	filed := make(map[uuid.UUID]bool, len(c.Files))
	for _, id := range c.Files {
		filed[id] = true
	}
	var out Change
	for _, r := range c.Rows {
		next, words := split(r)
		before, known := v.read[next.ID]
		switch {
		case filed[r.ID]:
			next.name(*file)
		case known && next.Size != 0:
			next.Object, next.ObjectHash, next.ObjectSize = before.row.Object, before.row.ObjectHash, before.row.ObjectSize
		}
		// What says the same as before keeps its envelope, since sealed again it would be
		// other bytes and look changed.
		var err error
		if next.Sealed = before.row.Sealed; !known || !words.equal(before.words) {
			if next.Sealed, err = v.keys.sealed(next.ID, words); err != nil {
				return Change{}, err
			}
		}
		if next.Reason = before.row.Reason; words.Reason != before.words.Reason {
			if next.Reason, err = v.keys.reason(next.ID, words.Reason); err != nil {
				return Change{}, err
			}
		}
		// An email that was read twice has two carriers, and rows are compared by which one they have.
		if reflect.DeepEqual(next.WorkingFor, before.row.WorkingFor) {
			next.WorkingFor = before.row.WorkingFor
		}
		moved := before.row
		moved.Step = next.Step
		switch {
		case known && next == before.row:
		case known && next == moved:
			out.Steps = append(out.Steps, next.Step)
		default:
			out.Rows = append(out.Rows, next)
		}
	}
	for _, n := range c.Counts {
		out.Counts = append(out.Counts, Count{Scope: n.Scope, Counter: n.Counter, Period: string(n.Period),
			Label: n.Label, Used: n.Used})
	}
	for _, b := range c.Blocks {
		out.Blocks = append(out.Blocks, Block{AddressKey: b.Address, Why: b.Why})
	}
	for _, id := range c.Gone {
		out.Gone = append(out.Gone, id.String())
	}
	return out, nil
}

// empty is whether there is nothing to write.
func (c Change) empty() bool {
	return len(c.Rows)+len(c.Steps)+len(c.Counts)+len(c.Blocks)+len(c.Gone) == 0
}

// list is a set of words as one bound value, `[]` for none.
func list[T ~string](of []T) (string, error) {
	if len(of) == 0 {
		return "[]", nil
	}
	text, err := json.Marshal(of)
	if err != nil {
		return "", fmt.Errorf("emaildomain: encode what is asked for: %w", err)
	}
	return string(text), nil
}

// atMost is how many rows a statement reads at most, where 0 is all of them.
func atMost(n int) int {
	if n <= 0 {
		return math.MaxInt32
	}
	return n
}
