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
// of its own. A record goes from the file once its append is acknowledged; a node killed
// before then finds the log holding all of it.

// errUnreadable is a record this build cannot judge: it needs a field, or a key, this
// node does not have.
var errUnreadable = errors.New("usage: a record this build cannot read")

// putBackPage is how many kept records a pass reads at once, each at most
// [LogMaxRecordBytes] and a busy seat's day some 10 KiB.
const putBackPage = 32

// putBack puts back what this node keeps for the log, for at most half a tick, so that a
// long backlog never holds back the days that are moving. The caller holds mu.
func (p *Publisher) putBack(ctx context.Context) error {
	if !p.ownChecked || p.republishing != nil || p.answered == nil || !p.deps.Caught() {
		return nil
	}
	until := time.Now().Add(p.deps.Every / 2) //fleettime:local this pass's own budget
	after := p.putBackAt
	for {
		page, err := p.deps.Store.UsageOwed(ctx, after, putBackPage)
		if err != nil {
			return err
		}
		if len(page) == 0 {
			break
		}
		for _, owed := range page {
			if time.Now().After(until) { //fleettime:local this pass's own budget
				p.putBackAt = after
				return nil
			}
			// THE NEXT TICK GOES ON PAST THIS ONE, whatever came of it: a record that
			// fails each time comes round again after all the others.
			after = owed
			if err := p.putBackOne(ctx, owed); err != nil {
				p.putBackAt = after
				return fmt.Errorf("usage: put back %s: %w", owed.Object, err)
			}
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

// putBackOne puts one kept record back, or leaves it where nothing this node does can.
func (p *Publisher) putBackOne(ctx context.Context, owed store.UsageOwed) error {
	if _, left := p.left[owed.Object]; left {
		return nil
	}
	rec, err := p.readOwed(owed)
	switch {
	case errors.Is(err, errUnreadable):
		p.left[owed.Object] = statelog.ReasonDeferred
		return nil
	case err != nil:
		return err
	}
	// PAST THE HISTORY every node's next record of the day would remove it again, but a
	// node-day's meters, which are kept for ever.
	if rec.Subject.Kind != KindMeters && rec.Subject.Day < p.oldestDay() {
		return p.deps.Store.SettleUsageOwed(ctx, owed)
	}
	for range appendTries {
		sent, err := p.returnToLog(ctx, rec)
		switch {
		case errors.Is(err, errRowsMoved):
			continue
		case errors.Is(err, errUnreadable):
			p.left[owed.Object] = statelog.ReasonDeferred
			return nil
		case err != nil:
			if reason, permanent := permanentRefusal(err); permanent {
				p.left[owed.Object] = reason
				p.deps.Logger.WarnContext(ctx, "usage_publish_refused",
					"subject", rec.Subject.String(), "reason", string(reason), "err", err,
					"detail", "this day stays in this node's own file and is tried again when "+
						"it next starts, and after a full log once that has taken a new day"+
						refusalRemedy(reason))
				return nil
			}
			return err
		}
		if sent {
			p.returned++
		} else {
			p.found++
		}
		return p.deps.Store.SettleUsageOwed(ctx, owed)
	}
	return errRowsMoved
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
	last, onLog, err := p.lastOnLog(ctx, rec.Subject)
	if err != nil {
		return false, err
	}
	seen, err := appliedNow(ctx, p.deps.Estate, rec.Subject)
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
