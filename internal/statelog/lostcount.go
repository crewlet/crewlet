package statelog

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
)

// lostCount says how many records go with one that a log lost: those of the rows' history from where the log parted from it.
//
// THE FIRST THAT ANYTHING SHOWS TO BE LOST counts, by three witnesses, since none alone sees every restore. The instants the broker
// stored them at: what the log holds that is younger than the rows' last record was written over their history. That misses what a
// LONGER copy brings back, which is older than that record and of another history. The rows' own reanchors: where the log no longer
// holds the record of one, it parted there or before. And the first record they went on without, where that was read off this log.
//
// EXACT ONLY WHERE THE RECORD BEFORE IT IS KNOWN TO BE THE ROWS' OWN, and "at least" that many elsewhere: a number that may be too
// low never looks like all that goes.
type lostCount struct {
	d    Domain
	spec StreamSpec
	db   ReadEstate
	log  VerifiedReader
	in   *ReanchorInputs

	// begins is the instant of the log's first record that can be read, zero where none can, and looked that it was looked for: ONCE,
	// since what can't be read before it can be all but the last.
	begins time.Time
	looked bool
}

// each fills in how many records go with each of lost, which rows stand after. of says who holds them.
func (c *lostCount) each(ctx context.Context, lost, rows []ReanchoredRows, of []LostRecord) (err error) {
	for i, r := range lost {
		if of[i].Records, of[i].AtLeast, err = c.of(ctx, r, rows, false); err != nil {
			return err
		}
	}
	return nil
}

// of is how many records up to s.Held the log lost, 0 where nothing says, and whether there may be more. rows is every reanchor that
// the rows which held it stand after, and own that they're this node's.
func (c *lostCount) of(ctx context.Context, s ReanchoredRows, rows []ReanchoredRows, own bool) (records uint64, atLeast bool, err error) {
	if s.Held.StoredAt.IsZero() || !SameRecord(s.Held.StreamCreatedAt, c.in.StreamCreatedAt) {
		return 0, false, nil
	}
	first := max(c.in.FirstSeq, 1)
	both, err := c.noYounger(ctx, s.Held)
	if err != nil {
		return 0, false, err
	}
	if both < first && first > 1 {
		return 0, false, nil // a trim took the last one that both hold
	}
	from := both + 1
	lacked, sure, err := c.lacked(ctx, s, rows, own, both)
	if err != nil {
		return 0, false, err
	}
	if sure {
		from = min(from, lacked)
	}
	went := wentThrough(rows, s.Held.Generation, c.in.StreamCreatedAt)
	for _, r := range rows {
		if !slices.Contains(went, r.Opened) {
			continue
		}
		there, holdsErr := HoldsRecord(ctx, c.log, r.Seq, r.StoredAt)
		if !there && holdsErr == nil && r.Seq > 0 && r.Seq < first {
			there, holdsErr = c.trimmed(ctx, r)
		}
		if holdsErr != nil {
			return 0, false, holdsErr
		}
		if there {
			continue
		}
		sure = false // it parted there OR BEFORE
		if r.Seq > 0 && !r.StoredAt.IsZero() {
			from = min(from, r.Seq)
		}
	}
	if sure && from > 1 {
		if sure, err = c.writesRows(ctx, from-1); err != nil {
			return 0, false, err
		}
	}
	return s.Held.Seq + 1 - min(from, s.Held.Seq+1), !sure, nil
}

// trimmed is whether a trim took the record of r, which lay below the log's first. NOT WHERE THAT ONE IS OLDER: the log came back from
// a copy that never held r's.
func (c *lostCount) trimmed(ctx context.Context, r ReanchoredRows) (bool, error) {
	for at := max(c.in.FirstSeq, 1); !c.looked && at <= c.in.LastSeq; at++ { // past what was erased, or can't be opened here
		_, _, stored, there, err := c.log.At(ctx, at)
		switch {
		case errors.Is(err, ErrRecordUnverified) || errors.Is(err, ErrRecordTampered) || err == nil && !there:
		case err != nil:
			return false, fmt.Errorf("statelog: read how old the first record of %s is, at sequence %d: %w", c.spec.Name, at, err)
		default:
			c.begins, c.looked = stored, true
		}
	}
	c.looked = true
	return !c.begins.IsZero() && !r.StoredAt.IsZero() &&
		!c.begins.Truncate(identityResolution).Before(r.StoredAt.Truncate(identityResolution)), nil
}

// noYounger is the last record of the log, up to held's place, that is no younger than held.
func (c *lostCount) noYounger(ctx context.Context, held HeldRecord) (uint64, error) {
	first := max(c.in.FirstSeq, 1)
	both, low, high := first-1, first-1, min(c.in.LastSeq, held.Seq)
	for low < high {
		mid := low + (high-low+1)/2
		at := mid
		var stored time.Time
		var there bool
		for ; ; at-- { // past what was erased, or can't be opened here
			var err error
			if _, _, stored, there, err = c.log.At(ctx, at); errors.Is(err, ErrRecordUnverified) || errors.Is(err, ErrRecordTampered) {
				there, err = false, nil
			}
			if err != nil {
				return 0, fmt.Errorf("statelog: read where the log parted from %s, at sequence %d: %w", held, at, err)
			}
			if there || at == low+1 {
				break
			}
		}
		switch {
		case !there:
			low = mid
		case stored.Truncate(identityResolution).After(held.StoredAt.Truncate(identityResolution)):
			high = at - 1
		default:
			both, low = at, mid
		}
	}
	return both, nil
}

// lacked is the first record of the log, up to the one at to and the one after it for none, that the rows of s went on without. KNOWN
// ONLY WHERE IT WAS READ OFF THIS LOG: by these rows' own ledger, or by the reanchor of s where the log still holds its record.
func (c *lostCount) lacked(ctx context.Context, s ReanchoredRows, rows []ReanchoredRows, own bool, to uint64) (from uint64, known bool,
	err error) {

	if own {
		from, _, err = lackedTo(ctx, c.d, c.spec, c.db, c.log, s.Held.Generation, c.in.FirstSeq, to)
		var missing *MissingRecord
		if errors.As(err, &missing) || errors.Is(err, ErrRecordUnverified) || errors.Is(err, ErrRecordTampered) {
			return 0, false, nil
		}
		return from, err == nil, err
	}
	at := slices.IndexFunc(rows, func(r ReanchoredRows) bool { return r.Opened == s.Opened })
	if s.Lacked == 0 || at < 0 {
		return 0, false, nil
	}
	known, err = HoldsRecord(ctx, c.log, rows[at].Seq, rows[at].StoredAt)
	return s.Lacked, known, err
}

// writesRows is whether the log's record at seq writes rows, so that the walk which found the first one lacked stopped at it. NO
// LEDGER NAMES A BARRIER, so whether the rows went through that one or another in its place isn't known.
func (c *lostCount) writesRows(ctx context.Context, seq uint64) (bool, error) {
	_, payload, _, there, err := c.log.At(ctx, seq)
	switch {
	case errors.Is(err, ErrRecordUnverified) || errors.Is(err, ErrRecordTampered) || err == nil && !there:
		return false, nil
	case err != nil:
		return false, fmt.Errorf("statelog: read what stands before the first record that %s lost, at sequence %d: %w", c.spec.Name, seq, err)
	}
	env, err := c.d.Envelope(payload)
	return err == nil && !frameworkRecord(env.Subject.Kind), nil
}
