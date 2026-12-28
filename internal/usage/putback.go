package usage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// PUTTING BACK what the log lost (owed.go), through the log, so every node applies it.
//
// Each kept record, whichever node's day it is, is joined with what this node's rows and
// the log's last record of it hold ([Join]), and appended on the condition that this record
// is still the last ([Publisher.append]). Where the log says as much already nothing is
// sent, so of the nodes that keep one history the first to send a day writes it.
//
// AFTER THIS NODE'S OWN PASS over its days (republish.go), which sends most of what is owed
// of its own. Records go from the file a page at a time, once their appends are
// acknowledged; a node killed before then finds the log holding all of them.

// errUnreadable is a record this build cannot judge: it needs a field, or a key, this
// node does not have.
var errUnreadable = errors.New("usage: a record this build cannot read")

// putBackPage is how many kept records a pass reads at once, each at most
// [LogMaxRecordBytes] and a busy seat's day some 10 KiB.
const putBackPage = 32

// owedKey names one kept record: an object can have one this build reads beside others it
// doesn't.
type owedKey struct {
	object string
	framed bool
	copy   int
}

func keyOf(rec store.UsageOwed) owedKey { return owedKey{rec.Object, rec.Framed, rec.Copy} }

// putBack puts back what this node keeps for the log, for at most half a tick, so that a
// long backlog never holds back the days that are moving. The caller holds mu.
func (p *Publisher) putBack(ctx context.Context) error {
	if !p.ownChecked || p.republishing != nil || p.answered == nil || !p.deps.Caught() {
		return nil
	}
	until := time.Now().Add(p.deps.Every / 2) //fleettime:local this pass's own budget
	for {
		page, err := p.deps.Store.UsageOwed(ctx, p.putBackAt, putBackPage)
		if err != nil {
			return err
		}
		if len(page) == 0 {
			break
		}
		settled, spent, err := p.putBackThese(ctx, page, until)
		// ONE WRITE FOR ALL OF THEM, where one each is a sync of the disk each.
		if err = errors.Join(err, p.deps.Store.SettleUsageOwed(ctx, settled)); err != nil || spent {
			return err
		}
	}
	p.putBackAt = store.UsageOwed{}
	if p.returned+p.found == 0 {
		return nil
	}
	p.deps.Logger.InfoContext(ctx, "usage_days_put_back", "sent", p.returned, "held", p.found,
		"kept", len(p.left), "detail", "the usage days this node kept are on the log again: it "+
			"sent some, and the log already held the rest; those still kept need a newer build "+
			"or are refused by the log")
	p.returned, p.found = 0, 0
	return nil
}

// putBackThese puts kept records back in turn, reporting those the file can forget, and
// whether until came before it was through.
func (p *Publisher) putBackThese(ctx context.Context, page []store.UsageOwed,
	until time.Time) (settled []store.UsageOwed, spent bool, err error) {

	for _, owed := range page {
		if time.Now().After(until) { //fleettime:local this pass's own budget
			return settled, true, nil
		}
		// THE NEXT TICK GOES ON PAST THIS ONE, whatever came of it: a record that
		// fails each time comes round again after all the others.
		p.putBackAt = owed
		done, err := p.putBackOne(ctx, owed)
		if err != nil {
			return settled, false, fmt.Errorf("usage: put back %s: %w", owed.Object, err)
		}
		if done {
			settled = append(settled, owed)
		}
	}
	return settled, false, nil
}

// putBackOne puts one kept record back, reporting whether the file can forget it, or
// leaves it where nothing this node does can.
func (p *Publisher) putBackOne(ctx context.Context, owed store.UsageOwed) (bool, error) {
	key := keyOf(owed)
	if _, left := p.left[key]; left {
		return false, nil
	}
	rec, err := p.readOwed(owed)
	switch {
	case errors.Is(err, errUnreadable):
		p.left[key] = statelog.ReasonDeferred
		return false, nil
	case err != nil:
		return false, err
	}
	// PAST THE HISTORY every node's next record of the day would remove it again, but a
	// node-day's meters, which are kept for ever.
	if rec.Subject.Kind != KindMeters && rec.Subject.Day < p.oldestDay() {
		return true, nil
	}
	for range appendTries {
		sent, err := p.returnToLog(ctx, rec)
		switch {
		case errors.Is(err, errRowsMoved):
			continue
		case errors.Is(err, errUnreadable):
			p.left[key] = statelog.ReasonDeferred
			return false, nil
		case err != nil:
			if reason, permanent := permanentRefusal(err); permanent {
				p.left[key] = reason
				p.deps.Logger.WarnContext(ctx, "usage_publish_refused",
					"subject", rec.Subject.String(), "reason", string(reason), "err", err,
					"detail", "this day stays in this node's own file and is tried again when "+
						"it next starts, and after a full log once that has taken a new day"+
						refusalRemedy(reason))
				return false, nil
			}
			return false, err
		}
		if sent {
			p.returned++
		} else {
			p.found++
		}
		return true, nil
	}
	return false, errRowsMoved
}

// oldestDay is the first day the rows keep, by the company's clock.
func (p *Publisher) oldestDay() string {
	return p.today().In(p.deps.Zone()).AddDate(0, 0, -HorizonDays).Format(time.DateOnly)
}

// readOwed decodes a kept record, [errUnreadable] where only another build, or a key
// this node has not got yet, reads it.
func (p *Publisher) readOwed(owed store.UsageOwed) (Record, error) {
	body := owed.Body
	if owed.Framed {
		var err error
		if body, err = p.deps.Records.Open(owed.Body); err != nil {
			return Record{}, fmt.Errorf("%w: %w", errUnreadable, err)
		}
	}
	return readable(Decode(body))
}

// readable turns a record's missing fields into [errUnreadable].
func readable(rec Record, err error) (Record, error) {
	var unread *statelog.UnreadError
	if errors.As(err, &unread) {
		return Record{}, fmt.Errorf("%w: %w", errUnreadable, err)
	}
	return rec, err
}

// returnToLog appends rec joined with what the fleet holds of its object, reporting false
// where the log's last record of it already says all of that.
func (p *Publisher) returnToLog(ctx context.Context, rec Record) (bool, error) {
	// THE ROWS BEFORE THE LOG. A peer's record applied after this read is one the append
	// refuses ([errRowsMoved]); applied between the two in the other order, it is in the
	// rows and not in last, and what the log holds already is sent again.
	seen, err := appliedNow(ctx, p.deps.Estate, rec.Subject)
	if err != nil {
		return false, err
	}
	last, onLog, err := p.lastOnLog(ctx, rec.Subject)
	if err != nil {
		return false, err
	}
	// THE LATER RECORD FIRST: a join keeps the first one's names.
	joined := rec
	if seen.version != 0 {
		joined = Join(seen.rec, joined)
	}
	if onLog {
		joined = Join(last, joined)
	}
	body, err := contentOf(joined)
	if err != nil {
		return false, err
	}
	if onLog {
		held, lastErr := contentOf(last)
		if lastErr != nil || bytes.Equal(held, body) {
			return false, lastErr
		}
	}
	joined.RecordEnvelope = RecordEnvelope{Subject: rec.Subject}
	res, err := p.append(ctx, joined, "usage-"+saltedDigest(body, p.salt()), seen)
	if err != nil {
		return false, err
	}
	if res.Outcome == statelog.OutcomeUnknown {
		return false, fmt.Errorf("the log did not say whether it took it (%s)", res.OpID)
	}
	return true, nil
}

// lastOnLog is the log's own last record of an object, false where it holds none.
func (p *Publisher) lastOnLog(ctx context.Context, s Subject) (Record, bool, error) {
	wire := topics.LogSubject(topics.UsageLogPrefix, string(s.Kind), s.ID())
	seq, found, err := p.deps.Records.LastSeq(ctx, wire)
	if err != nil || !found {
		return Record{}, false, err
	}
	_, body, _, held, err := p.deps.Records.At(ctx, seq)
	switch {
	case errors.Is(err, statelog.ErrRecordUnverified):
		return Record{}, false, fmt.Errorf("%w: %w", errUnreadable, err)
	case err != nil:
		return Record{}, false, err
	case !held:
		// Replaced since its sequence was read.
		return Record{}, false, errRowsMoved
	}
	rec, err := readable(Decode(body))
	return rec, err == nil, err
}

// contentOf is a record's bytes without its envelope. Its edition is left in: a join keeps
// the log's, so it tells no two apart.
func contentOf(r Record) ([]byte, error) {
	r.RecordEnvelope = RecordEnvelope{Subject: r.Subject}
	return r.Encode()
}
