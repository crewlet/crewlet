package shortcopy

import (
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/logging"
)

const (
	// passWithin is how long a stop takes at most to begin handing leads on: what is left by then goes where the server sends it, as
	// all did before. Each takes some milliseconds, and one that gets no answer handOverWait.
	passWithin = 5 * time.Second
	// passAtOnce is how many mailboxes are handed on side by side: a fleet has one for each seat, some hundred, and the stop waits.
	passAtOnce = 16
)

// PassLeads gives what this member leads of a mailbox to the copy that is best known to be whole, before its server stops.
// THE SERVER ASKS NOBODY ABOUT THAT: as it stops it gives each lead to any member that has the whole log, one whose copy lacks letters
// among them. Consumers step over those there, and this member drops them too as it starts beside that leader.
//
// WHERE IT CAN'T TELL ([record.passes]) IT ASKS NOTHING, and the server chooses. Nor does it hold up or refuse a stop.
func (w *Watch) PassLeads() {
	if w == nil {
		return
	}
	stops, _ := w.stopped()
	if _, unlisted := stoppedOf(stops); unlisted { // Its server refuses what this asks for.
		return
	}
	own, err := w.ownCopies()
	if err != nil {
		return
	}
	began := time.Now()
	w.mu.Lock()
	to := w.record.passes(own, began)
	w.mu.Unlock()
	if len(to) == 0 {
		return
	}
	opts := asked
	opts.Consumer = true
	led := map[string][]string{}
	if info, err := w.ns.Jsz(&opts); err == nil {
		led, _ = consumersLed(info, w.ns.Name())
	}
	var all sync.WaitGroup
	free := make(chan struct{}, passAtOnce)
	for stream, member := range to {
		free <- struct{}{}
		if time.Since(began) > passWithin {
			break
		}
		all.Go(func() {
			defer func() { <-free }()
			w.passes(stream, member, own[stream].leads, led[stream])
		})
	}
	all.Wait()
}

// passes has member lead stream, where this one does, and those of its consumers that this one leads.
func (w *Watch) passes(stream, member string, leads bool, consumers []string) {
	body, err := json.Marshal(server.JSApiLeaderStepdownRequest{Placement: &server.Placement{Preferred: member}})
	if err != nil {
		return
	}
	if leads {
		err = w.asksToLead(handOver{pair: pair{stream: stream}, to: member})
	}
	for _, name := range consumers {
		w.tells(server.JSApiConsumerLeaderStepDownT, stream, name, body)
	}
	kept := !soon(func() bool {
		return !w.leads.JetStreamIsStreamLeader(server.DEFAULT_GLOBAL_ACCOUNT, stream) && w.stay(stream, consumers) == 0
	})
	if log := logging.Get("shortcopy").With("stream", stream, "to", member); kept {
		log.Warn("mailbox_leads_not_passed_on", "error", err,
			"detail", "this member stops, and the server chooses who leads the mailbox: maybe one whose copy is less sure to be whole")
	} else if leads || len(consumers) > 0 {
		log.Info("mailbox_leads_passed_on", "detail", "this member stops, and another one's copy is less sure to be whole")
	}
}

// trust is what is known of a copy as its mailbox's leads are handed on.
type trust int

const (
	// trustShort was found short, or stands still.
	trustShort trust = iota
	// trustUnsure is in doubt since a crash, or no look found it whole, which a stop asks for too ([record.uncompared]). TO BE IN NO DOUBT
	// ISN'T ENOUGH ([record.doubtOf]), for one that no look has reached yet is in none.
	trustUnsure
	// trustCut was found whole, but a short leader may have cut it down since. It stays so for as long as a short copy is left.
	trustCut
	trustWhole
)

// trusts is what is known of member's copy, beside mine of the same stream.
func (r *record) trusts(stream string, member peerID, mine streamCopy) trust {
	p, c, doubt := pair{stream, member}, r.said[member].copies[stream], r.doubtOf(stream, member)
	switch {
	case c.writes == writingStopped || doubt == doubtShort:
		return trustShort
	case c.writes != writingOn || c.group != mine.group || doubt != doubtNone || r.told(p) != copyWhole:
		return trustUnsure
	case !r.countsWhole(p):
		return trustCut
	}
	return trustWhole
}

// passes is who gets the leads of each mailbox of own by name as this member stops, of the copies that are there: one that counts as
// whole, where another doesn't. Of several it is the one that is furthest in its log.
//
// WITHOUT ONE IT IS A COPY THAT MAY HAVE BEEN CUT DOWN, BUT ONLY WHERE ALL OTHERS ARE SHORT. One that is unsure may alone hold what the
// short leader lacked, which may be this very member, and would lose it under that lead for certain. The server may choose it.
func (r *record) passes(own map[string]streamCopy, now time.Time) map[string]string {
	to := map[string]string{}
	for stream, mine := range own {
		if !mine.dropsOnAcks {
			continue
		}
		best := map[trust]peerID{}
		for _, member := range slices.Sorted(slices.Values(mine.members)) {
			if member == r.self || r.away(member, now) {
				continue
			}
			is := r.trusts(stream, member, mine)
			if was, any := best[is]; !any || r.said[member].copies[stream].last > r.said[was].copies[stream].last {
				best[is] = member
			}
		}
		whole, known := best[trustWhole]
		cut, maybe := best[trustCut]
		_, short := best[trustShort]
		switch _, unsure := best[trustUnsure]; {
		case known && len(best) > 1:
			to[stream] = r.names.of(whole)
		case !known && maybe && short && !unsure:
			to[stream] = r.names.of(cut)
		}
	}
	return to
}
