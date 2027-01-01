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
// WHERE ALL ARE KNOWN ALIKE ([trust]) IT ASKS NOTHING, and the server chooses. Nor does it hold up or refuse a stop.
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

// trust is how well a copy is known to be whole as its mailbox's leads are handed on: not at all where it is in doubt or no look found it
// whole, which is what a stop waits for too ([record.uncompared]), and less where a short leader may have cut it down since.
type trust int

const (
	trustNone trust = iota
	trustSeems
	trustWhole
)

// trusts is how well member's copy is known to be whole, which this member has one of the same group of. TO BE IN NO DOUBT ISN'T ENOUGH
// ([record.doubtOf]), for one that no look has reached yet is in none.
func (r *record) trusts(stream string, member peerID, mine streamCopy) trust {
	p, c := pair{stream, member}, r.said[member].copies[stream]
	switch {
	case c.writes != writingOn || c.group != mine.group || r.doubtOf(stream, member) != doubtNone || r.told(p) != copyWhole:
		return trustNone
	case !r.countsWhole(p):
		return trustSeems
	}
	return trustWhole
}

// passes is who gets the leads of each mailbox of own by name as this member stops: of the copies that are there the most trusted one,
// and of several the one that is furthest in its log. Nobody where all are trusted alike.
//
// ONE THAT A SHORT LEADER MAY HAVE CUT DOWN GETS THEM WHERE THE REST IS TRUSTED LESS. It stays like that for as long as a short copy is
// left, and lacks no more than that leader, while the rest may be that one.
func (r *record) passes(own map[string]streamCopy, now time.Time) map[string]string {
	to := map[string]string{}
	for stream, mine := range own {
		if !mine.dropsOnAcks {
			continue
		}
		least, most, best := trustWhole, trustNone, peerID("")
		for _, member := range slices.Sorted(slices.Values(mine.members)) {
			if member == r.self || r.away(member, now) {
				continue
			}
			is := r.trusts(stream, member, mine)
			least = min(least, is)
			if is > most || is == most && best != "" && r.said[member].copies[stream].last > r.said[best].copies[stream].last {
				most, best = is, member
			}
		}
		if most > least {
			to[stream] = r.names.of(best)
		}
	}
	return to
}
