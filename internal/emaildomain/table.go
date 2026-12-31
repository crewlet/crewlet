package emaildomain

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/events/types"
)

// THE COLUMNS OF email_messages, each beside the field it holds, in one list: the applier's
// statements, the reader's and the order both bind and scan in are made from it, so none
// of them can put one column's value into another.

// column is one column of the table and where a row keeps it.
type column struct {
	name string
	at   any
}

// moving are the columns a step moves ([Step]).
func (s *Step) moving() []column {
	return []column{
		{"state", &s.State}, {"reason", &s.Reason}, {"agent_key", &s.AgentKey}, {"word", &s.Word},
		{"asked_at", &s.AskedAt}, {"silent", &s.Silent}, {"due_at", &s.DueAt}, {"answer_by", &s.AnswerBy},
		{"tries", &s.Tries}, {"rewrites", &s.Rewrites}, {"counted_at", &s.CountedAt}, {"sent_at", &s.SentAt},
		{"shuts", &s.Shuts}, {"handed_at", &s.HandedAt}, {"told", &s.Told}, {"claimed_by", &s.ClaimedBy},
		{"claims", &s.Claims}, {"copies", &s.Copies}, {"leaving", &s.Leaving}, {"encryption", &s.Encryption},
	}
}

// columns are all of a row's.
func (r *Row) columns() []column {
	return append(append([]column{{"id", &r.ID}}, r.moving()...), []column{
		{"thread", &r.Thread}, {"answers", &r.Answers}, {"also", &r.Also}, {"agent", &r.Agent}, {"out", &r.Out},
		{"kind", &r.Kind}, {"who", &r.Who}, {"at", &r.At}, {"new", &r.New}, {"spf", &r.SPF},
		{"same_key", &r.SameKey}, {"word_key", &r.WordKey},
		{"message_key", &r.MessageKey}, {"return_key", &r.ReturnKey}, {"address_key", &r.AddressKey},
		{"writer_key", &r.WriterKey}, {"domain_key", &r.DomainKey}, {"ref", &r.Ref}, {"sealed", &r.Sealed},
		{"size", &r.Size}, {"object", orNull{&r.Object}}, {"object_hash", &r.ObjectHash},
		{"object_size", &r.ObjectSize}, {"working_for", carrier{&r.WorkingFor}},
		{"working_for_account", orNull{&r.WorkingForAccount}}, {"stray", &r.Stray},
	}...)
}

// names are the names of columns, each written by as and joined by commas.
func names(columns []column, as func(name string) string) string {
	out := make([]string, len(columns))
	for i, c := range columns {
		out[i] = as(c.name)
	}
	return strings.Join(out, ", ")
}

// places are where columns are bound from or scanned into.
func places(columns []column) []any {
	out := make([]any, len(columns))
	for i, c := range columns {
		out[i] = c.at
	}
	return out
}

// orNull is a text the table holds as NULL where there is none.
type orNull struct{ text *string }

// Value is [driver.Valuer].
func (n orNull) Value() (driver.Value, error) {
	if *n.text == "" {
		return nil, nil
	}
	return *n.text, nil
}

// Scan is [database/sql.Scanner].
func (n orNull) Scan(v any) error {
	switch v := v.(type) {
	case nil:
		*n.text = ""
	case string:
		*n.text = v
	case []byte:
		*n.text = string(v)
	default:
		return fmt.Errorf("emaildomain: a text is stored as a %T", v)
	}
	return nil
}

// carrier is whom an email was written for as the table holds it: its JSON, and NULL for nobody
// named, as in every other table that keeps one (ADR-0109).
type carrier struct{ of **types.WorkingFor }

// Value is [driver.Valuer]. A pin that no seat's carrier holds is kept as a stranger's
// ([types.WorkingFor.Kept]).
func (c carrier) Value() (driver.Value, error) {
	if *c.of == nil {
		return nil, nil
	}
	text, err := json.Marshal((*c.of).Kept())
	if err != nil {
		return nil, fmt.Errorf("emaildomain: encode whom an email was written for: %w", err)
	}
	return string(text), nil
}

// Scan is [database/sql.Scanner]. What doesn't read as anybody is a stranger, who holds nothing.
func (c carrier) Scan(v any) error {
	var text string
	if err := (orNull{&text}).Scan(v); err != nil {
		return err
	}
	*c.of = nil
	if text == "" {
		return nil
	}
	if err := json.Unmarshal([]byte(text), c.of); err != nil || *c.of == nil {
		*c.of = &types.WorkingFor{Kind: types.WorkingForStranger}
	}
	return nil
}
