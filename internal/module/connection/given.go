package connection

import (
	"context"
	"fmt"
	"slices"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// Seen reads the ledger's record of an agent at the connection, the zero one where it
// has none.
type Seen func(ctx context.Context, agent string) (seataccess.Record, error)

// StoredWithin is [Connection.Stored] for what asks the vendor for an agent's credential:
// what the agent was given is held to what the vendor last showed its account to have
// ([within]). A record that can't be read is an error, never what the company wants.
func (c *Connection) StoredWithin(read Lookup, seen Seen) func(ctx context.Context, agent, place string) (any, bool, error) {
	stored := c.Stored(read)
	return func(ctx context.Context, agent, place string) (any, bool, error) {
		if !c.Module.Makes() || !c.Module.IsGiven(place) {
			return stored(ctx, agent, place)
		}
		rec, err := seen(ctx, agent)
		if err != nil {
			return nil, false, fmt.Errorf("what %s has at %s: %w", agent, c.Module.Title, err)
		}
		lane := seataccess.Lane(c.Name)
		own := c.agents()[agent]
		want := own.want
		held := within(lane, want, rec.Lanes[lane].Observed, c.Module.Reach())
		if len(want.Scope) > 0 && len(held.Scope) == 0 {
			// NONE OF WHAT IT IS NARROWED TO IS THERE YET. Left out, that would be a
			// request for all there is.
			return nil, false, &module.Missing{Place: place}
		}
		v, ok := c.Module.Given(place, held.Permissions, held.Scope, own.named)
		return v, ok, nil
	}
}

// within is what an agent's credential is asked for with: of all the company wants for
// it, what its account had when the vendor was last read. A vendor refuses a credential
// for more than the account has, all of it, so one asked for with a raise that waits for
// somebody there would cost the agent what it had. A lowering counts at once, and a raise
// with the pass that finds it there.
//
// AN ACCOUNT NOBODY HAS SEEN YET is asked for as wanted: there is nothing to lose, and
// the vendor's no counts as not yet.
func within(lane seataccess.Lane, want seataccess.Desired, seen seataccess.Observed, reach *module.Scope) seataccess.Desired {
	if !seen.Exists {
		return want
	}
	held := map[string]module.PermissionLevel{}
	for key, level := range want.Permissions {
		if has := seen.Permissions[key]; has.Rank() < level.Rank() {
			level = has
		}
		if level.Rank() > 0 {
			held[key] = level
		}
	}
	want.Permissions = held
	// AN ACCOUNT NARROWED TO NOTHING reaches everything, but where the file says that it
	// has to be narrowed.
	if len(seen.Scope) > 0 || reach != nil && reach.Required {
		want.Scope = slices.DeleteFunc(slices.Clone(want.Scope), func(entry string) bool {
			return !slices.ContainsFunc(seen.Scope, func(has string) bool {
				return seataccess.ScopeKey(lane, has) == seataccess.ScopeKey(lane, entry)
			})
		})
	}
	return want
}
