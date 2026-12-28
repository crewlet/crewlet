package connection

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// familyOf is base and every connection of c's that rests on it, but for the one called name.
func familyOf(c *config.Company, name, base string) ([]*Connection, error) {
	var out []*Connection
	for _, other := range append([]string{base}, c.RestOn(base)...) {
		if other == name {
			continue
		}
		of, err := Of(c, other)
		if err != nil {
			return nil, fmt.Errorf("connection: %s: what shares its accounts: %w", name, err)
		}
		out = append(out, of)
	}
	return out, nil
}

// besides is where else each of these agents is among the module's products, by handle: on
// there, or with an account that the ledger keeps or that a create may have made
// ([ask.Beside]).
//
// NOTHING IS TOLD WHERE A LEDGER CAN'T BE READ, and so nothing is asked: a program that
// thinks an agent is nowhere else deletes the account that another product works with.
func (c *Connection) besides(ctx context.Context, records func(context.Context, string) (map[string]seataccess.Record, error),
	handles []string,
) (map[string][]ask.Beside, error) {
	family, err := c.family()
	if err != nil || len(family) == 0 {
		return nil, err
	}
	out := map[string][]ask.Beside{}
	for _, o := range family {
		if records == nil {
			return nil, fmt.Errorf("connection: %s: nothing here reads the accounts at %s, which it may share", c.Name, o.Name)
		}
		held, err := records(ctx, o.Name)
		if err != nil {
			return nil, fmt.Errorf("connection: %s: reading the accounts at %s, which it may share: %w", c.Name, o.Name, err)
		}
		for _, handle := range handles {
			rec := held[handle]
			if on := o.HasOwn(handle); on || rec.Held() || !rec.Tried.IsZero() {
				out[handle] = append(out[handle], ask.Beside{Name: o.Module.Name, On: on})
			}
		}
	}
	for _, at := range out {
		slices.SortFunc(at, func(a, b ask.Beside) int { return strings.Compare(a.Name, b.Name) })
	}
	return out, nil
}
