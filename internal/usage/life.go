package usage

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/store"
)

// THE LIVES OF A NODE'S FILE, and why there are any: the package doc.
//
// ONE BEGINS AT A START whose file can't prove it is the one that ran last, or comes up under
// another node id ([store.DB.TakeUsageStart]). What that can't see is a whole volume put
// back, the proof with it: there one begins where the newest record of the current life can't
// be this file's own past ([Publisher.checkOwn]), carrying a higher edition than the file,
// which raises its own before each publish ([Publisher.raise]), or can't be read any more. At
// worst that is one too many, which splits a day into two rows and loses nothing.

// life is the current one's name in a subject.
func (p *Publisher) life() string { return p.lives[len(p.lives)-1].Key }

// mine reports whether node is a life of this node's file.
func (p *Publisher) mine(node string) bool {
	for _, l := range p.lives {
		if l.Key == node {
			return true
		}
	}
	return false
}

// readFile reads the file's lives, the last of them this node's.
func (p *Publisher) readFile(ctx context.Context) (store.UsageFile, error) {
	file, err := p.deps.Store.UsageFile(ctx)
	if err != nil {
		return store.UsageFile{}, err
	}
	if n := len(file.Lives); n == 0 || file.Lives[n-1].Node() != p.deps.NodeID {
		return store.UsageFile{}, fmt.Errorf("usage: no start of this node's file was taken under "+
			"node id %q, so nothing says which usage days its rows count in: take one first "+
			"(store.DB.TakeUsageStart)", p.deps.NodeID)
	}
	return file, nil
}

// lowerSince has the current life begin no later than now, where the clock it began by was
// ahead: the busy time of what this node runs counts from there.
func (p *Publisher) lowerSince(ctx context.Context, now time.Time) error {
	last := &p.lives[len(p.lives)-1]
	if !last.Since.After(now) {
		return nil
	}
	if err := p.deps.Store.LowerUsageSince(ctx, now); err != nil {
		return err
	}
	last.Since = now
	clear(p.marks)
	return nil
}

// raise answers the edition a record of this file's days goes out under.
//
// ON DISK BEFORE THE RECORD GOES, and once for each derivation: a backup that holds the
// edition was taken after the rows of every record under it were read, so it holds them.
func (p *Publisher) raise(ctx context.Context) (int64, error) {
	if p.edition != 0 {
		return p.edition, nil
	}
	edition, err := p.deps.Store.RaiseUsageEdition(ctx, p.deps.Now())
	if err != nil {
		return 0, err
	}
	p.edition = edition
	return edition, nil
}

// share is one life's part of a day.
type share struct {
	life string
	rows store.UsageRows
}

// shares is a day once for each life, the current one last.
//
// EVERY LIFE, whatever its time and the day's: a row's time is its writer's clock, a charge
// counts in the day it names, and a batch kept in custody on the days it falls on.
func (p *Publisher) shares() []share {
	out := make([]share, len(p.lives))
	for i, l := range p.lives {
		out[i] = share{life: l.Key, rows: store.UsageRows{From: l.From, Since: l.Since}}
		if i > 0 {
			out[i-1].rows.Until = l.From
		}
	}
	// EVERY ROW BEFORE THE OLDEST TOO, so none counts nowhere.
	out[0].rows.From = 0
	return out
}

// deriveDay derives each life's part of a day, live segments and parked turns in the
// current one's, and publishes it, reporting whether every part settled. A day older than
// the dispatch ledger keeps a fire is derived without its schedules.
//
// AN EARLIER LIFE'S PART only where it has a row, and not again while it reads as seen says it
// did when it last settled: nothing writes a row of its starts any more, though a custody
// batch that settles can make some of them count. A nil seen derives each.
func (p *Publisher) deriveDay(ctx context.Context, day period.Window, now time.Time,
	live *store.UsageLive, seen map[string]store.UsageMark) (bool, error) {

	settled := true
	var failed []error
	for _, s := range p.shares() {
		w := usageWindow(day, nil)
		w.Rows = &s.rows
		var mark store.UsageMark
		earlier := s.life != p.life()
		if earlier {
			var err error
			if mark, err = p.deps.Store.UsageMark(ctx, w); err != nil {
				return false, errors.Join(append(failed,
					fmt.Errorf("usage: fingerprint %s of %s: %w", day.Label, s.life, err))...)
			}
			if last, ok := seen[s.life]; mark == (store.UsageMark{}) || ok && last == mark {
				continue
			}
		} else {
			w.Live = live
		}
		p.edition = 0
		derived, err := p.deps.Store.UsageForDay(ctx, w)
		if err != nil {
			return false, errors.Join(append(failed,
				fmt.Errorf("usage: derive %s of %s: %w", day.Label, s.life, err))...)
		}
		p.held = append(p.held, derived.Held...)
		if day.Start.Before(now.Add(-p.deps.FireHistory)) {
			derived.Schedules = nil
		}
		sent, err := p.publishDay(ctx, s.life, day.Label, derived)
		failed = append(failed, err)
		settled = settled && sent
		if earlier && sent && seen != nil {
			seen[s.life] = mark
		}
	}
	return settled, errors.Join(failed...)
}
