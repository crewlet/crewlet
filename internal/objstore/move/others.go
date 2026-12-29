package move

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/crewlet/crewlet/internal/objstore"
)

// Holds is the first files by name that b holds, as many as one question of the rows takes ([objstore.WalkPage]).
//
// WHAT NO LISTING NAMES AS A FILE'S, by its name or for want of a date, isn't among them: the collector leaves it alone as well.
func Holds(ctx context.Context, b objstore.Backend) ([]objstore.Key, error) {
	first := objstore.NewSmallest[objstore.Key, struct{}](objstore.WalkPage, objstore.Key.Compare)
	err := (&side{Backend: b}).list(ctx, objstore.Namespace, pastOurs, func(i objstore.Info) bool {
		key, foreign := objstore.KeyOfName(i.Name)
		return foreign != nil || first.Add(key, struct{}{})
	})
	if err != nil && !errors.Is(err, objstore.ErrUndated) {
		return nil, fmt.Errorf("objstore/move: list what the store holds already: %w", err)
	}
	return slices.Collect(maps.Keys(first.Held())), nil
}

// Others reports whether held, the first files of a store that none of the company's went into yet ([Holds]), are another company's, or
// what one was left with: there are some, and none of rows names any.
//
// NO FILE MAY GO WHERE SUCH FILES ARE. The collector would take them for leftovers of this company's and delete them a day later
// (internal/objstore/collect). A store with one that a row names had the company's files before, and what else is there is its own.
func Others(ctx context.Context, held []objstore.Key, rows Rows) (bool, error) {
	if len(held) == 0 {
		return false, nil
	}
	named, whole, err := rows.Named(ctx, held, true)
	switch {
	case err != nil:
		return false, fmt.Errorf("objstore/move: read which files name the objects: %w", err)
	case len(named) == 0 && !whole:
		return false, errors.New("objstore/move: this node can't read every row that names a file")
	}
	return len(named) == 0, nil
}
