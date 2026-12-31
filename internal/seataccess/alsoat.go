package seataccess

import (
	"context"
	"errors"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
)

// AlsoAt is where else each seat of here, kind's records, has the account it has at kind, by
// handle: at a sibling connection ([config.Company.Siblings]) whose ledger has the same
// account ID for it. A seat with two accounts is not among them.
//
// A LEDGER THAT CAN'T BE READ IS ANSWERED AS UNREAD, for every seat with an account, beside
// the error: whoever is told nothing takes the account for kind's alone, and deletes it.
func AlsoAt(ctx context.Context, c *config.Company, kind integration.Kind, here map[string]Record,
	read func(context.Context, integration.Kind) (map[string]Record, error),
) (map[string][]OtherUse, error) {
	held := make(map[string]string, len(here))
	for handle, rec := range here {
		if rec.Held() {
			held[handle] = rec.Account.ID
		}
	}
	if len(held) == 0 {
		return nil, nil
	}
	out := map[string][]OtherUse{}
	var unread error
	for _, name := range c.Siblings(string(kind)) {
		other := OtherUse{Kind: integration.Kind(name), Name: KindNameIn(c, integration.Kind(name))}
		there, err := read(ctx, other.Kind)
		if err != nil {
			other.Unread, unread = true, errors.Join(unread, err)
		}
		for handle, id := range held {
			if rec := there[handle]; other.Unread || rec.Held() && rec.Account.ID == id {
				out[handle] = append(out[handle], other)
			}
		}
	}
	return out, unread
}
