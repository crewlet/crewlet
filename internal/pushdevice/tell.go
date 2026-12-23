package pushdevice

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/personpush"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/webpush"
)

const (
	// leastRest is how long a push service that could not take a message, or a
	// device it asked to slow down for, is left alone where it named no longer,
	// and mostRest the longest it is, however long it named: the next message
	// after an outage is worth an attempt within the hour.
	leastRest = time.Minute
	mostRest  = time.Hour

	// tokenRest is how long a device is left alone once its push service would
	// not take the company's token for it.
	tokenRest = 10 * time.Minute
)

// To is a device its person has on, as a message goes to it.
type To struct {
	ID     string
	Person uuid.UUID
	// Groups are what it is told, those this build knows.
	Groups []personpush.Group
	// AddedAt is when it was turned on, SeenAt when its browser last said so.
	//fleettime:local they shape only what its person is told
	AddedAt, SeenAt time.Time
}

// On is every device messages go to, ordered by id: those nobody removed, made
// for the key they go out under. Whether one still stands is asked as a message
// goes to it ([Devices.Tell]).
func (d *Devices) On(ctx context.Context) ([]To, error) {
	key, err := d.ServerKey(ctx)
	if err != nil {
		return nil, err
	}
	all, err := d.o.Records.ListPushDevices(ctx)
	if err != nil {
		return nil, fmt.Errorf("pushdevice: list the devices: %w", err)
	}
	var out []To
	for _, rec := range all {
		person, err := uuid.Parse(rec.Person)
		if err != nil || rec.Removed || rec.Key != key {
			continue
		}
		out = append(out, To{ID: rec.ID, Person: person, Groups: groupsOf(rec), AddedAt: rec.AddedAt.Shown(),
			SeenAt: rec.SeenAt.Shown()})
	}
	return out, nil
}

// Tell makes at most one attempt to hand m to a device, and answers what became
// of it: [webpush.Gone] of a device that is over, whoever says so, and
// [webpush.Retry] too where nothing was sent, because this node cannot say
// whether the device stands or its push service is being left alone.
//
// ON ITS RECORD AS IT IS NOW, never as the caller listed it: somebody who has
// just removed a phone they lost must not have one more message land on it.
func (d *Devices) Tell(ctx context.Context, to To, m webpush.Message) webpush.Outcome {
	s, err := d.sends(ctx)
	if err != nil {
		log.WarnContext(ctx, "push_message_unsendable", "device", to.ID, "error", err.Error())
		return webpush.Retry
	}
	rec, found, err := d.o.Records.PushDevice(ctx, to.ID)
	if err != nil {
		log.WarnContext(ctx, "push_message_unsendable", "device", to.ID, "error", err.Error())
		return webpush.Retry
	}
	if !found || rec.Removed || rec.Person != to.Person.String() {
		return webpush.Gone
	}
	if on, over := d.stands(ctx, rec, s.key.Public()); over != "" {
		// THE SWEEP ENDS IT, saying why.
		return webpush.Gone
	} else if !on {
		return webpush.Retry
	}
	at, err := open(d.o.Cipher, rec)
	if err != nil {
		log.WarnContext(ctx, "push_device_unopened", "device", to.ID, "person", to.Person, "error", err.Error())
		return webpush.Retry
	}
	service := at.Subscription.Service()
	if d.rests(to.ID, service) {
		return webpush.Retry
	}
	answer := d.send(ctx, s, at.Subscription, m)
	if ctx.Err() != nil && answer.Outcome == webpush.Retry {
		// NOBODY'S FAILURE but the caller's leaving.
		return webpush.Retry
	}
	switch {
	case answer.Outcome == webpush.Gone && !d.settled(ctx, rec):
		d.rest(to.ID, leastRest)
		return webpush.Retry
	case answer.Outcome == webpush.Gone:
		d.gone(ctx, rec, answer)
	case refusesTheToken(answer):
		log.WarnContext(ctx, "push_token_refused", "device", to.ID, "service", service, "status", answer.Status,
			"reason", answer.Reason, "hint", "the push service won't take this node's signature; check its clock")
		d.rest(to.ID, tokenRest)
		return webpush.Retry
	case answer.Outcome == webpush.Refused:
		log.WarnContext(ctx, "push_message_refused", "device", to.ID, "service", service, "status", answer.Status,
			"reason", answer.Reason)
	case answer.Outcome == webpush.Retry:
		who, wait := service, min(max(answer.After, leastRest), mostRest)
		if answer.Status == http.StatusTooManyRequests {
			// ASKED OF ONE DEVICE'S MESSAGES, never of the service's.
			who = to.ID
		}
		log.WarnContext(ctx, "push_service_resting", "device", to.ID, "service", service, "status", answer.Status,
			"reason", answer.Reason, "seconds", int(wait.Seconds()))
		d.rest(who, wait)
	}
	return answer.Outcome
}

// refusesTheToken reports an answer about who sent the message and not about
// the message: 401 and 403 (RFC 8292, section 4.2).
func refusesTheToken(a webpush.Answer) bool {
	return a.Outcome == webpush.Refused && (a.Status == http.StatusUnauthorized || a.Status == http.StatusForbidden)
}

// settled reports whether a device was added long enough ago for its push
// service to know it ([knownWithin]).
func (d *Devices) settled(ctx context.Context, rec coord.PushDevice) bool {
	now, err := coord.ReadStoreNow[coord.InPositions](ctx, d.o.Records)
	return err == nil && rec.AddedAt.StoodFor(now, knownWithin)
}

// gone ends a device its push service has no subscription for any more. One
// written since it was read is left to the next message's answer.
func (d *Devices) gone(ctx context.Context, rec coord.PushDevice, answer webpush.Answer) {
	// WHATEVER ITS CALLER DOES NEXT: the push service won't say it twice where
	// nothing more is sent.
	ended, err := d.o.Records.DeletePushDevice(context.WithoutCancel(ctx), rec)
	if err != nil {
		log.WarnContext(ctx, "push_device_not_ended", "device", rec.ID, "person", rec.Person, "error", err.Error())
		return
	}
	if ended {
		log.InfoContext(ctx, "push_device_ended", "device", rec.ID, "person", rec.Person,
			"why", "its push service no longer has it", "status", answer.Status)
	}
}

// send makes one attempt and counts it.
func (d *Devices) send(ctx context.Context, s *sending, sub webpush.Subscription, m webpush.Message) webpush.Answer {
	answer := s.sender.Send(ctx, sub, m)
	if d.o.Metrics != nil {
		d.o.Metrics.Add(metrics.PushMessages, 1, metrics.Attrs{"service": serviceName(sub.Service()),
			"outcome": string(answer.Outcome)})
	}
	return answer
}

// rests reports whether any of who is being left alone.
func (d *Devices) rests(who ...string) bool {
	now := d.o.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, w := range who {
		if d.resting[w].After(now) {
			return true
		}
	}
	return false
}

// rest leaves who alone for a while.
func (d *Devices) rest(who string, wait time.Duration) {
	now := d.o.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	maps.DeleteFunc(d.resting, func(_ string, until time.Time) bool { return !until.After(now) })
	d.resting[who] = now.Add(wait)
}

// serviceName is a push service as a metric names it: whose browsers it serves,
// or "other", so that no device adds a series of its own.
func serviceName(origin string) string {
	at, err := url.Parse(origin)
	if err != nil {
		return "other"
	}
	for _, known := range []struct{ host, name string }{
		{"fcm.googleapis.com", "google"},
		{"push.services.mozilla.com", "mozilla"},
		{"push.apple.com", "apple"},
		{"notify.windows.com", "microsoft"},
	} {
		if host := at.Hostname(); host == known.host || strings.HasSuffix(host, "."+known.host) {
			return known.name
		}
	}
	return "other"
}
