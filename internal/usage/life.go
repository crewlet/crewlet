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
// ONE BEGINS where the newest record of the current one can't be this file's own past
// ([Publisher.checkOwn]): it carries a higher edition than the file, which raises its own
// before each publish ([Publisher.raise]), or it can't be read any more. At worst that is
// one too many, which splits a day into two rows and loses nothing. Under another node id
// one begins at the start itself ([store.DB.TakeUsageStart]).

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

// readFile reads the file's lives, the node's id alone where no start was taken.
func (p *Publisher) readFile(ctx context.Context) (store.UsageFile, error) {
	file, err := p.deps.Store.UsageFile(ctx)
	if err != nil {
		return store.UsageFile{}, err
	}
	if len(file.Lives) == 0 {
		file.Lives = []store.UsageLife{{Key: p.deps.NodeID}}
	}
	if last := file.Lives[len(file.Lives)-1]; last.Node() != p.deps.NodeID {
		return store.UsageFile{}, fmt.Errorf("usage: this node's file counts its usage under node id %q, "+
			"not %q, so its days can't be published: a start under another id has to be taken "+
			"first (store.DB.TakeUsageStart)", last.Node(), p.deps.NodeID)
	}
	return file, nil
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

// share is one life's part of a day: its rows, nil for every row of the day.
type share struct {
	life string
	rows *store.UsageRows
}

// sharesOf is a day once for each life that may have rows in it, the current one last.
//
// EVERY LIFE THAT CAN, the later ones of a day before they began too: a charge counts in
// the day it names, and a batch kept in custody on the days it falls on.
func (p *Publisher) sharesOf(day period.Window) []share {
	first := 0
	for i, l := range p.lives {
		if i > 0 && !day.Start.Before(l.Since.Add(store.UsageStray)) {
			first = i
		}
	}
	if first == len(p.lives)-1 {
		return []share{{life: p.life()}}
	}
	var out []share
	for i := first; i < len(p.lives); i++ {
		rows := &store.UsageRows{From: p.lives[i].From, Since: p.lives[i].Since}
		if i == first {
			// EVERY ROW BEFORE IT TOO, so none counts nowhere.
			rows.From = 0
		}
		if i+1 < len(p.lives) {
			rows.Until = p.lives[i+1].From
		}
		out = append(out, share{life: p.lives[i].Key, rows: rows})
	}
	return out
}

// deriveDay derives each life's part of a day, live segments and parked turns in the
// current one's, and publishes it, reporting whether every part settled. A day older than
// the dispatch ledger keeps a fire is derived without its schedules.
func (p *Publisher) deriveDay(ctx context.Context, day period.Window, now time.Time,
	live *store.UsageLive) (bool, error) {

	settled := true
	var failed []error
	for _, s := range p.sharesOf(day) {
		w := usageWindow(day, nil)
		w.Rows = s.rows
		if s.life == p.life() {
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
	}
	return settled, errors.Join(failed...)
}
