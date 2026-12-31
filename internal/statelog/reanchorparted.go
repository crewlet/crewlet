package statelog

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/words"
)

// AheadPeer is a peer that counts and stands on a record the log doesn't hold.
type AheadPeer struct {
	GivenUp

	// Held is whether this node's rows went through that very record ([RowsHold]).
	Held Held
}

// Held is whether a node's rows went through a record that the log lost.
type Held string

const (
	// HeldUntold is that they can't tell any more, which is never "yes": a reanchor asks.
	HeldUntold Held = ""
	// HeldThere is that they did.
	HeldThere Held = "there"
	// HeldAnother is that they went through another one in its place.
	HeldAnother Held = "another"
)

// Valid is whether h is one of them.
func (h Held) Valid() bool { return h == HeldUntold || h == HeldThere || h == HeldAnother }

// RowsHold is whether this node's rows went through the record at that peer stands on, by its sequence and
// the broker's instant: a restored log gave one sequence to two records.
//
// ANOTHER LINE SHOWS IN THE INSTANTS. What a line got after a restore is stored after all that the other had,
// so rows that went through that very record hold none of its generation that is no higher and later, nor one
// no lower and earlier. The ledger names what wrote rows, [NewestConsumed]'s table what a gate dropped too, and the
// checkpoint the record they stand at: a read's barrier below that leaves no trace. A peer at 0 of generation 0 has read
// nothing yet, and a row that says nothing of what its node had read names that place too ([PeerReadBefore]): THAT COUNTS
// AS HELD, since there is no record to ask about.
func RowsHold(ctx context.Context, d Domain, spec StreamSpec, db ReadEstate, at GivenUp) (Held, error) {
	if at.Generation == 0 && at.Seq == 0 {
		return HeldThere, nil
	}
	t, err := newTables(d, spec)
	if err != nil {
		return HeldUntold, err
	}
	cp, own, found, err := reanchoredCheckpoint(ctx, db, spec.Name)
	stored := encodeInstant(at.StoredAt)
	if err != nil || !found || stored == 0 {
		return HeldUntold, err
	}
	held, another := false, false
	see := func(gen uint32, seq uint64, storedAt time.Time) {
		instant := encodeInstant(storedAt)
		held = held || seq == at.Seq && instant == stored
		another = another || instant != 0 && gen == at.Generation && (seq <= at.Seq && instant > stored || seq >= at.Seq && instant < stored)
	}
	see(cp.At.Generation, cp.At.Seq, cp.StoredAt)
	for _, r := range own {
		see(r.opened, r.openerSeq, r.openerAt)
	}
	if err := db.Read(ctx, func(tx *sql.Tx) error {
		for table, where := range map[string][]any{t.ops: nil, t.deferred: nil, "statelog_consumed WHERE stream = ?": {t.stream}} {
			if table == "" {
				continue
			}
			var there, other sql.NullBool
			err := tx.QueryRowContext(ctx, `
				SELECT MAX(position % ? = ? AND stored_at = ?),
					MAX(position / ? = ? AND stored_at > 0 AND
						(position % ? <= ? AND stored_at > ? OR position % ? >= ? AND stored_at < ?))
				FROM `+table, append([]any{int64(GenerationStride), int64(at.Seq), stored,
				int64(GenerationStride), int64(at.Generation), int64(GenerationStride), int64(at.Seq), stored,
				int64(GenerationStride), int64(at.Seq), stored}, where...)...).Scan(&there, &other)
			if err != nil {
				return fmt.Errorf("statelog: read whether %s's rows hold record %d of generation %d: %w", spec.Name,
					at.Seq, at.Generation, err)
			}
			held, another = held || there.Bool, another || other.Bool
		}
		return nil
	}); err != nil {
		return HeldUntold, err
	}
	switch {
	case held:
		return HeldThere, nil
	case another:
		return HeldAnother, nil
	}
	return HeldUntold, nil
}

// further is the peers whose rows hold, or may hold, history that neither the log nor these rows do: one past
// them, and one BEHIND them by its number whose record they aren't shown to have gone through.
//
// OF AN EARLIER GENERATION TOO, whose tail was lost to everybody else when the next one was opened. But there one that is AWAY
// counts only where the log shows the loss. Where a trim may have taken its record it looks like a healthy one that read a
// barrier last, which leaves no trace in these rows.
func (in ReanchorInputs) further() []AheadPeer {
	return slices.DeleteFunc(slices.Clone(in.Ahead), func(p AheadPeer) bool {
		trimmed := p.Generation < in.Generation && p.Held == HeldUntold && p.Seq < in.FirstSeq
		return !in.beyond(p.GivenUp) && (p.Held == HeldThere || trimmed && in.away(p.Node))
	})
}

// away is whether the register shows that node doesn't run.
func (in ReanchorInputs) away(node string) bool {
	return slices.ContainsFunc(in.Others, func(r RegisterRow) bool { return r.Node == node && !r.Runs })
}

// beyond is whether g stands past these rows.
func (in ReanchorInputs) beyond(g GivenUp) bool {
	return g.Generation > in.Generation || g.Generation == in.Generation && g.Seq > in.reach()
}

// parted says of each of peers behind these rows what it may hold of its own, "" for none.
func (in ReanchorInputs) parted(peers []AheadPeer) string {
	var said []words.Said
	for _, p := range peers {
		switch {
		case in.beyond(p.GivenUp):
		case p.Held == HeldAnother:
			said = append(said, words.Said(fmt.Sprintf("%q stands on record %d of generation %d, which the log lost, and "+
				"this node's rows went through another one there, so what it read there up to that one is in its own rows alone, and nobody can count it here",
				p.Node, p.Seq, p.Generation)))
		default:
			said = append(said, words.Said(fmt.Sprintf("%q stands on record %d of generation %d, which the log lost, and "+
				"this node can't tell any more whether its rows went through that one, so they may lack it and others before it",
				p.Node, p.Seq, p.Generation)))
		}
	}
	if len(said) == 0 {
		return ""
	}
	return words.And(said)
}

// partedNodes is the peers that [ReanchorInputs.parted] speaks of.
func (in ReanchorInputs) partedNodes() (nodes []string) {
	for _, p := range in.further() {
		if !in.beyond(p.GivenUp) {
			nodes = append(nodes, p.Node)
		}
	}
	return nodes
}

// givenOf is the rows of peers, as a forced reanchor gives them up.
func givenOf(peers []AheadPeer) []GivenUp {
	out := make([]GivenUp, len(peers))
	for i, p := range peers {
		out[i] = p.GivenUp
	}
	return out
}
