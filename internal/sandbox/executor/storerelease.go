package executor

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// storeRelease names the rows of a store's table by which a worker holds a
// piece of work until a stated time: a row of one of Kinds in Status whose
// Until lies past its Since. A take's rebuild ends each at its Since
// ([rebuild.release]), because the worker ended with its run: carried as it
// was, the hold would keep the seat's next run from that work until it lapsed.
// Every other row is carried as it is, a state this names nothing of included.
type storeRelease struct {
	Table      string   `json:"table"`
	KindColumn string   `json:"kind_column"`
	Kinds      []string `json:"kinds"`
	StateIn    string   `json:"state_in"`
	State      string   `json:"state"`
	Since      string   `json:"since"`
	Until      string   `json:"until"`
}

// release ends in the copy each hold rl names, once the rows are copied and
// before the store's triggers are made, so none fires. A store without the
// table, or one whose table lacks a column rl names, is of a shape nobody
// measured, and is carried as it is.
func (r *rebuild) release(ctx context.Context, rl storeRelease, tables []string) error {
	if !slices.Contains(tables, rl.Table) {
		return nil
	}
	have, err := r.columns(ctx, rl.Table)
	if err != nil {
		return err
	}
	for _, c := range []string{rl.KindColumn, rl.StateIn, rl.Since, rl.Until} {
		if !slices.Contains(have, c) {
			return nil
		}
	}
	args := []any{rl.State}
	for _, k := range rl.Kinds {
		args = append(args, k)
	}
	since, until := quoteIdent(rl.Since), quoteIdent(rl.Until)
	stmt := fmt.Sprintf("UPDATE %s SET %s = %s WHERE %s = ? AND %s IN (%s) AND %s > %s", quoteIdent(rl.Table),
		until, since, quoteIdent(rl.StateIn), quoteIdent(rl.KindColumn),
		strings.TrimSuffix(strings.Repeat("?, ", len(rl.Kinds)), ", "), until, since)
	if _, err = r.to.ExecContext(ctx, stmt, args...); err != nil {
		return r.refused(fmt.Errorf("ending the holds of %q: %w", rl.Table, err))
	}
	return r.account(ctx)
}
