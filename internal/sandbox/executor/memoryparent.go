package executor

import (
	"context"
	"path"
	"slices"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// A SCOPE WHOSE PARENT LIES OUTSIDE THE BOX'S HOME is not the box's to empty: a
// person may keep files of their own there, and another box may work there. A
// launch neither empties nor restores it and a take takes nothing from it
// ([executorkeep.LeftPlaceUnusable]); the harness uses it as it does a person's.
// WHERE THE PARENT REALLY LIES DECIDES, never whether a link stands above it.
// Judged at the launch and again at the take, as the run may have moved it.
//
// A harness that keeps its memory where a variable names is given a directory
// of the box's own instead ([memoryMove]). Claude Code's agent memories have no
// such switch we know of but CLAUDE_CODE_REMOTE_MEMORY_DIR, which moves the auto
// memory's default too, and nobody has measured what else.

// memoryMove is another directory of the box's own a harness keeps scopes in
// where theirs lies outside the home: each of Scopes, by its Dir, at the
// directory it names under the row's root, the variable Name, set to Value under
// that root, telling the harness.
type memoryMove struct {
	Name, Value string
	Scopes      map[string]string
}

// movedPins is pins, the harness's own, with the variable that moves its memory
// where the launch moved it (placing), in the place of one of that name.
func (r *Runner) movedPins(placing memoryPlacing, paths Paths, pins []Pinned) []Pinned {
	row, on := memoryOf(r.harness.Name())
	if !on || !placing.moved {
		return pins
	}
	pins = slices.DeleteFunc(slices.Clone(pins), func(p Pinned) bool { return p.Name == row.Move.Name })
	return append(pins, Pinned{Name: row.Move.Name, Value: path.Join(row.Root(paths), row.Move.Value)})
}

// moved is row with its [memoryStore.Move]'s scopes where the move keeps them.
func (row memoryStore) moved() memoryStore {
	row.Scopes = slices.Clone(row.Scopes)
	for i, s := range row.Scopes {
		if at, ok := row.Move.Scopes[s.Dir]; ok {
			row.Scopes[i].At = at
		}
	}
	return row
}

// recorded is row as the launch rec records kept its scopes.
func (row memoryStore) recorded(rec memoryLaunch) memoryStore {
	if rec.Moved && row.Move != nil {
		return row.moved()
	}
	return row
}

// scopeParents is the directory each of row's scopes, stored, stands in, in a box
// whose placed scopes places names; for a keyed one places names none for, the
// directory above the one its keys lie in; and for a folder around others itself, which
// no launch removes or makes.
func (row memoryStore) scopeParents(paths Paths, places map[string]string) map[string]string {
	parents := map[string]string{}
	for _, s := range row.Scopes {
		dir, ok := s.inBox(places)
		if !ok && s.Key == nil {
			continue
		}
		if !ok {
			dir = s.at()
		}
		at := path.Join(row.Root(paths), dir)
		if !s.Around {
			at = path.Dir(at)
		}
		parents[s.stored()] = at
	}
	return parents
}

// scopeSides is the [homeSide] of the directory each of row's scopes, stored, stands in
// ([memoryStore.scopeParents]); a folder around others that is a link is [homeLinked], whoever
// made it and wherever it leads: its harness's sign-in and sessions are behind it. One that is
// a part of a file is where that file is ([filePart.At]).
func (row memoryStore) scopeSides(ctx context.Context, box sandbox.Sandbox, paths Paths,
	places map[string]string) (map[string]homeSide, error) {
	var stay []string
	for _, s := range row.Scopes {
		if s.Around {
			stay = append(stay, s.stored())
		}
	}
	sides, err := homeSides(ctx, box, paths.Home, row.scopeParents(paths, places), stay...)
	for _, s := range row.partScopes(nil) {
		if err != nil {
			break
		}
		var side homeSide
		if _, side, err = s.Part.At(ctx, box, paths); side != homeInside {
			sides[s.stored()] = side
		}
	}
	return sides, err
}

// scopesOutside is which of row's scopes, stored, stand in a directory not known
// to lie in the box's home ([memoryStore.scopeSides]): for a launch, nothing it may empty.
func (row memoryStore) scopesOutside(ctx context.Context, box sandbox.Sandbox, paths Paths,
	places map[string]string) (map[string]bool, error) {
	sides, err := row.scopeSides(ctx, box, paths, places)
	return notInside(sides), err
}

// notInside is each name of sides, whose directory is not known to lie in the home.
func notInside(sides map[string]homeSide) map[string]bool {
	outside := map[string]bool{}
	for stored := range sides {
		outside[stored] = true
	}
	return outside
}

// scopesElsewhere is which of row's scopes, stored, stand in a directory that
// really lies outside the box's home, or are a folder around others that is a link:
// for a take, whose listing itself names one a link that leads nowhere hides
// ([executorkeep.LeftUnlisted]).
func (row memoryStore) scopesElsewhere(ctx context.Context, box sandbox.Sandbox, paths Paths,
	places map[string]string) (map[string]bool, error) {
	sides, err := row.scopeSides(ctx, box, paths, places)
	outside := map[string]bool{}
	for stored, side := range sides {
		if side == homeOutside || side == homeLinked {
			outside[stored] = true
		}
	}
	return outside, err
}

// movable reports whether row's memory moves from places: its harness has a
// variable to move it by, one of the scopes that go is in outside, and no
// setting of the person's or the box's chose where one stands, as facts tell,
// which is theirs.
func (row memoryStore) movable(outside map[string]bool, facts memoryFacts) bool {
	out := false
	for _, s := range row.Scopes {
		if _, goes := row.Move.Scopes[s.Dir]; goes {
			if s.Place != nil && s.Place(facts).By != "" {
				return false
			}
			out = out || outside[s.stored()]
		}
	}
	return out
}
