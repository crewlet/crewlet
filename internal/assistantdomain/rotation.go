package assistantdomain

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/secrets"
)

// SealedCount is how many of the assistant's sealed values sit under each
// keyring key.
//
// Never moved to a newer one: a value is written once and leaves only with its
// conversation's purge, so some stay under an older key for as long as somebody
// keeps using a conversation.
type SealedCount struct {
	Values secrets.KeyCounts `json:"values,omitempty"`
}

// sealedColumns is every column of this domain that holds a keyring envelope,
// by table: what [Reader.SealedKeys] counts. A test holds it to the schema, so
// a sealed column added there is counted here too.
var sealedColumns = []struct{ table, column string }{
	{"assistant_conversations", "title_sealed"},
	{"assistant_conversations", "summary_sealed"},
	{"assistant_conversations", "plans_sealed"},
	{"assistant_turns", "page_title_sealed"},
	{"assistant_messages", "text_sealed"},
	{"assistant_messages", "page_title_sealed"},
	{"assistant_messages", "attachments_sealed"},
	{"assistant_steps", "body_sealed"},
	{"assistant_cards", "body_sealed"},
	{"assistant_proposals", "query_sealed"},
	{"assistant_proposals", "body_sealed"},
	{"assistant_proposals", "card_sealed"},
	{"assistant_proposals", "receipt_sealed"},
	{"assistant_parked", "messages_sealed"},
	{"assistant_audit_reads", "reason_sealed"},
	{"assistant_files", "name_sealed"},
}

// sealedValuesQuery selects every non-empty sealed value of the domain.
var sealedValuesQuery = func() string {
	parts := make([]string, 0, len(sealedColumns))
	for _, c := range sealedColumns {
		parts = append(parts, fmt.Sprintf("SELECT %[2]s FROM %[1]s WHERE length(%[2]s) > 0",
			c.table, c.column))
	}
	return strings.Join(parts, "\nUNION ALL\n")
}()

// SealedKeys counts every sealed value this node's rows hold, by the keyring
// key each is sealed under, opening none of them.
//
// A file's content, sealed into an object, counts too, by its row's
// `content_key`, so no object is fetched.
func (r *Reader) SealedKeys(ctx context.Context) (SealedCount, error) {
	out := SealedCount{Values: secrets.KeyCounts{}}
	err := r.read(ctx, DomainScope(), true, func(tx *sql.Tx) error {
		clear(out.Values)
		if err := secrets.CountKeys(ctx, tx, sealedValuesQuery, out.Values); err != nil {
			return err
		}
		return countContentKeys(ctx, tx, out.Values)
	})
	if err != nil {
		return SealedCount{}, fmt.Errorf("assistantdomain: count the sealed values by key: %w", err)
	}
	return out, nil
}

// countContentKeys adds every file's content to into, by its row's key.
func countContentKeys(ctx context.Context, tx *sql.Tx, into secrets.KeyCounts) error {
	rows, err := tx.QueryContext(ctx, `SELECT content_key, COUNT(*) FROM assistant_files
		WHERE length(content_key) > 0 GROUP BY content_key`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var (
			key string
			n   int
		)
		if err := rows.Scan(&key, &n); err != nil {
			_ = rows.Close()
			return err
		}
		into[key] += n
	}
	return errors.Join(rows.Err(), rows.Close())
}
