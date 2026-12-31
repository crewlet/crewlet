package pushdevice

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/personpush"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/webpush"
)

var log = logging.Get("push_devices")

// SecretName is the company secret its push key is derived from.
const SecretName = "push/server-key"

const (
	// MaxDevices is the most devices a person is told on: a laptop, a phone and
	// a tablet in two browsers each, and room besides. It bounds what one
	// notification costs, since each device is sent its own.
	MaxDevices = 10

	// firstTTL is how long a push service holds the message that says
	// notifications are on: for whoever is looking now, and noise once they
	// are not.
	firstTTL = 10 * time.Minute

	// knownWithin is how long after a browser subscribed its push service may
	// still say it has no such browser, and askAgain how long apart
	// [Devices.TurnOn] asks it meanwhile. Google's says so of two in five at
	// first, whose servers then disagree for up to ten seconds: the last of 424
	// was known after 10.4 (Chrome 158, 2026-12-23). Half as long again, and half
	// of the 30 s a dashboard waits for its answer.
	knownWithin = 15 * time.Second
	askAgain    = 500 * time.Millisecond

	// tries bounds the writes of one record that lose their race to another:
	// two of a browser's own tabs loading at once, at most.
	tries = 5
)

// The refusals a surface tells apart.
var (
	// ErrUnavailable is a node that sends no push messages: a push service
	// takes none without an https address of whoever sends, and a press on one
	// opens the dashboard there.
	ErrUnavailable = errors.New("pushdevice: notifications on a device need an https `api.external_url`")
	// ErrTooMany is a device past [MaxDevices].
	ErrTooMany = fmt.Errorf("pushdevice: a person is told on at most %d devices", MaxDevices)
)

// Off is why a browser is told nothing.
type Off string

const (
	// OffRemoved is a device its person removed from another one.
	OffRemoved Off = "removed"
	// OffEnded is a device the engine keeps no more: its session was ended, or
	// its browser had not been seen for [MaxUnseen].
	OffEnded Off = "ended"
	// OffServerKey is a browser subscribed under a key the company does not
	// send under: it takes messages once it has subscribed again.
	OffServerKey Off = "server_key"
	// OffRefused is a browser whose push service would not take its first
	// message.
	OffRefused Off = "refused"
)

// Kept is what became of a browser's statement: on under ID, or Off and why.
type Kept struct {
	ID  string
	Off Off
	// Added reports a device its person was not told on until now, rather than
	// one confirmed.
	Added bool
	// Reached reports, of a device just turned on, that its push service took
	// the first message.
	Reached bool
}

// Records is the fleet's devices, and the clock their instants are on
// (ADR-0210): coord.Fleet is the implementation.
type Records interface {
	coord.PushDevices
	coord.StoreClocks
}

// Metrics is the recorder messages are counted through.
type Metrics interface {
	Add(name string, n uint64, attrs metrics.Attrs)
}

// Options builds [Devices]. All but Client, Now and Metrics are required.
type Options struct {
	Records Records
	// Identity is this node's identity rows (iamdomain.Reader).
	Identity session.Directory
	// KeyCounts is whether the key with that tag, which a session's bearer was signed
	// under, still lets people in, and whether this node has it ([session.Signer.KeyCounts]).
	KeyCounts func(tag string) (counts, known bool)
	// Cipher is the fleet keyring.
	Cipher secrets.Cipher
	// Secret answers the company's push secret ([SecretName]), minting it where
	// no node has.
	Secret func(context.Context) (string, error)
	// External is the address the dashboard is served at (`api.external_url`).
	External string
	// Client sends messages; nil is one held to public addresses.
	Client *http.Client
	// Now is the clock tokens are signed on; nil is time.Now.
	Now func() time.Time
	// Metrics counts each message by its push service and what became of it.
	Metrics Metrics
}

// Devices is the browsers the company's people are told on.
type Devices struct {
	o Options

	// sending is the sender once the company's key is known. HELD ONCE
	// RESOLVED, and only then: the key never changes while a company runs, and a
	// failure is the next caller's to try again.
	mu      sync.Mutex
	sending *sending

	// resting is what is left alone for now, and until when: a push service by
	// its origin, a device by its id ([Devices.Tell]).
	resting map[string]time.Time
}

// sending is the company's key and the sender that signs with it.
type sending struct {
	key    *webpush.Key
	sender *webpush.Sender
}

// New builds the devices over the fleet's records.
func New(o Options) (*Devices, error) {
	if o.Records == nil || o.Identity == nil || o.KeyCounts == nil || o.Cipher == nil || o.Secret == nil {
		return nil, errors.New("pushdevice: devices need their records, the identity rows, the keys that let people in, " +
			"a keyring and the company's secret")
	}
	probe, err := o.Cipher.Encrypt("", "push_device/probe")
	if err != nil {
		return nil, fmt.Errorf("pushdevice: the keyring cannot seal: %w", err)
	}
	if !secrets.IsEnvelope(probe) {
		return nil, errors.New("pushdevice: the keyring sealed a value that names no key")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Devices{o: o, resting: map[string]time.Time{}}, nil
}

// Available reports whether this node sends push messages at all
// ([ErrUnavailable]).
func (d *Devices) Available() bool { return strings.HasPrefix(d.o.External, "https://") }

// ServerKey is the public key a browser subscribes under.
func (d *Devices) ServerKey(ctx context.Context) (string, error) {
	s, err := d.sends(ctx)
	if err != nil {
		return "", err
	}
	return s.key.Public(), nil
}

// currentKey is the key a device must have been made for, or "" on a node that
// sends nothing, where a device made for another key can wait for one that does.
func (d *Devices) currentKey(ctx context.Context) (string, error) {
	if !d.Available() {
		return "", nil
	}
	return d.ServerKey(ctx)
}

// sends resolves the company's key and its sender.
func (d *Devices) sends(ctx context.Context) (*sending, error) {
	if !d.Available() {
		return nil, ErrUnavailable
	}
	d.mu.Lock()
	held := d.sending
	d.mu.Unlock()
	if held != nil {
		return held, nil
	}
	secret, err := d.o.Secret(ctx)
	if err != nil {
		return nil, fmt.Errorf("pushdevice: the company's push key: %w", err)
	}
	key, err := webpush.NewKey(secret)
	if err != nil {
		return nil, err
	}
	sender, err := webpush.NewSender(webpush.Options{Key: key, Contact: d.o.External, Client: d.o.Client, Now: d.o.Now})
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.sending == nil {
		d.sending = &sending{key: key, sender: sender}
	}
	return d.sending, nil
}

// List is the devices a person is told on, the one seen last first.
func (d *Devices) List(ctx context.Context, person uuid.UUID) ([]Device, error) {
	all, err := d.o.Records.ListPushDevices(ctx)
	if err != nil {
		return nil, fmt.Errorf("pushdevice: list the devices: %w", err)
	}
	all = slices.DeleteFunc(all, func(rec coord.PushDevice) bool { return rec.Person != person.String() || rec.Removed })
	if len(all) == 0 {
		return nil, nil
	}
	key, err := d.currentKey(ctx)
	if err != nil {
		return nil, err
	}
	var out []Device
	for _, rec := range all {
		if _, over := d.stands(ctx, rec, key); over == "" {
			out = append(out, d.shown(ctx, rec))
		}
	}
	slices.SortStableFunc(out, func(a, b Device) int { return b.SeenAt.Compare(a.SeenAt) })
	return out, nil
}

// shown is a record as its person's list shows it.
func (d *Devices) shown(ctx context.Context, rec coord.PushDevice) Device {
	out := Device{ID: rec.ID, Groups: groupsOf(rec), AddedAt: rec.AddedAt.Shown(), SeenAt: rec.SeenAt.Shown()}
	at, err := open(d.o.Cipher, rec)
	if err != nil {
		log.WarnContext(ctx, "push_device_unopened", "device", rec.ID, "person", rec.Person, "error", err.Error())
		return out
	}
	out.Agent, out.Service = at.Agent, at.Subscription.Service()
	return out
}

// groupsOf is what a record's device is told. A GROUP A NEWER BUILD ADDED is one
// this one tells nobody of.
func groupsOf(rec coord.PushDevice) []personpush.Group {
	var out []personpush.Group
	for _, group := range rec.Groups {
		if group := personpush.Group(group); group.Valid() {
			out = append(out, group)
		}
	}
	return out
}

// TurnOn is a person turning notifications on in the browser they are at, which
// is told so at once. The caller has asked their proof ([Caller.Proved]).
func (d *Devices) TurnOn(ctx context.Context, c Caller, s Stated) (Kept, error) {
	sending, err := d.sends(ctx)
	if err != nil {
		return Kept{}, err
	}
	first, err := d.first()
	if err != nil {
		return Kept{}, err
	}
	kept, err := d.write(ctx, sending.key.Public(), c, s, true)
	if err != nil || kept.Off != "" {
		return kept, err
	}
	answer := d.introduce(ctx, sending, s.Subscription, first)
	log.InfoContext(ctx, "push_device_added", "device", kept.ID, "person", c.Person,
		"service", s.Subscription.Service(), "answer", answer.Outcome, "status", answer.Status, "reason", answer.Reason)
	switch {
	case ctx.Err() != nil && kept.Added:
		// THE PAGE THAT ASKED HAS LEFT, and shows it off when it is next opened:
		// so it is.
		return Kept{}, errors.Join(ctx.Err(), d.drop(context.WithoutCancel(ctx), c, kept.ID))
	case answer.Outcome == webpush.Gone, answer.Outcome == webpush.Refused:
		// NOTHING WILL EVER ARRIVE, so nothing is kept.
		return Kept{Off: OffRefused}, d.drop(context.WithoutCancel(ctx), c, kept.ID)
	}
	kept.Reached = answer.Outcome == webpush.Delivered
	return kept, nil
}

// introduce sends a browser its first message, and sends it again while its push
// service has no such browser yet ([knownWithin]).
func (d *Devices) introduce(ctx context.Context, s *sending, sub webpush.Subscription, m webpush.Message) webpush.Answer {
	for began := time.Now(); ; {
		answer := d.send(ctx, s, sub, m)
		if answer.Outcome != webpush.Gone || time.Since(began) >= knownWithin {
			return answer
		}
		select {
		case <-ctx.Done():
			// CUT SHORT, SO NOT BELIEVED: a browser that was on already stays so.
			answer.Outcome = webpush.Retry
			return answer
		case <-time.After(askAgain):
		}
	}
}

// Keep is what a browser with notifications on states at every load: that it
// still takes them, for the person signed in on it now.
func (d *Devices) Keep(ctx context.Context, c Caller, s Stated) (Kept, error) {
	key, err := d.ServerKey(ctx)
	if err != nil {
		return Kept{}, err
	}
	kept, err := d.write(ctx, key, c, s, false)
	if errors.Is(err, ErrTooMany) {
		// NOBODY ASKED FOR ANYTHING at a load, so there is nothing to refuse.
		return Kept{Off: OffEnded}, nil
	}
	return kept, err
}

// write puts a browser's statement on its record as c's, on and seen now, or
// says why it is told nothing: key is the one messages go out under. DECIDED
// INSIDE THE WRITE'S OWN RACE, on the record each try reads, so a removal that
// lands first is never written over.
func (d *Devices) write(ctx context.Context, key string, c Caller, s Stated, pressed bool) (Kept, error) {
	if err := s.check(); err != nil {
		return Kept{}, err
	}
	id, person := idOf(s.Subscription.Endpoint), c.Person.String()
	sealed, err := seal(d.o.Cipher, id, person, s)
	if err != nil {
		return Kept{}, err
	}
	for range tries {
		rec, found, err := d.o.Records.PushDevice(ctx, id)
		if err != nil {
			return Kept{}, fmt.Errorf("pushdevice: read device %s: %w", id, err)
		}
		var off Off
		if !pressed {
			off = keeps(c, rec, found)
		}
		if off == "" && s.ServerKey != key {
			off = OffServerKey
		}
		if off != "" {
			if found && rec.Person != person {
				// SOMEBODY ELSE'S, who is not at this browser any more: it is
				// told nothing of theirs from now on.
				if _, err = d.o.Records.DeletePushDevice(ctx, rec); err != nil {
					return Kept{}, fmt.Errorf("pushdevice: end device %s: %w", id, err)
				}
			}
			return Kept{Off: off}, nil
		}
		known := found && holds(c, rec)
		next := coord.PushDevice{ID: id, Person: person, Session: c.Session, Key: key, Sealed: sealed,
			Groups: s.groups()}
		if known {
			next.AddedAt = rec.AddedAt
		} else if err = d.room(ctx, person, key); err != nil {
			return Kept{}, err
		}
		var won bool
		if found {
			next.Version = rec.Version
			won, err = d.o.Records.UpdatePushDevice(ctx, next)
		} else {
			won, err = d.o.Records.AddPushDevice(ctx, next)
		}
		if err != nil {
			return Kept{}, fmt.Errorf("pushdevice: write device %s: %w", id, err)
		}
		if won {
			return Kept{ID: id, Added: !known}, nil
		}
	}
	return Kept{}, contended(id)
}

// holds reports a record c turned on, or confirmed, since every session of
// theirs was last ended at once.
func holds(c Caller, rec coord.PushDevice) bool {
	return rec.Person == c.Person.String() && !rec.Removed && rec.Session.Epoch == c.Session.Epoch &&
		rec.Session.Generation == c.Session.Generation
}

// keeps decides what a browser's own statement, with nobody pressing anything,
// makes of its record: "" to write it, or why the browser is off.
func keeps(c Caller, rec coord.PushDevice, found bool) Off {
	switch {
	case found && rec.Person != c.Person.String():
		// WHOEVER SIGNS IN NEXT HAS ASKED FOR NOTHING, however fresh their
		// proof.
		return OffEnded
	case found && rec.Removed:
		return OffRemoved
	case found && holds(c, rec), c.Proved:
		return ""
	}
	return OffEnded
}

// room refuses a person past [MaxDevices], and drops the oldest of the devices
// they removed past as many, so neither grows with how often they change their
// mind.
func (d *Devices) room(ctx context.Context, person, key string) error {
	all, err := d.o.Records.ListPushDevices(ctx)
	if err != nil {
		return fmt.Errorf("pushdevice: list the devices: %w", err)
	}
	var on int
	var removed []coord.PushDevice
	for _, rec := range all {
		if rec.Person != person {
			continue
		}
		if rec.Removed {
			removed = append(removed, rec)
			continue
		}
		if _, over := d.stands(ctx, rec, key); over == "" {
			on++
		}
	}
	if on >= MaxDevices {
		return ErrTooMany
	}
	slices.SortStableFunc(removed, func(a, b coord.PushDevice) int {
		return b.SeenAt.Shown().Compare(a.SeenAt.Shown())
	})
	for _, rec := range removed[min(len(removed), MaxDevices):] {
		if _, err := d.o.Records.DeletePushDevice(ctx, rec); err != nil {
			return fmt.Errorf("pushdevice: end device %s: %w", rec.ID, err)
		}
	}
	return nil
}

// first is the message that says notifications are on.
func (d *Devices) first() (webpush.Message, error) {
	payload, err := webpush.Notification{Title: "Notifications are on",
		Body: "Crewlet tells you here when something waits for you.",
		Open: d.o.External + "/dashboard#/inbox", Tag: "notifications-on"}.Encode()
	if err != nil {
		return webpush.Message{}, err
	}
	return webpush.Message{Payload: payload, TTL: firstTTL, About: "notifications-on"}, nil
}

// drop ends a device c has just turned on, where it is still theirs.
func (d *Devices) drop(ctx context.Context, c Caller, id string) error {
	for range tries {
		rec, found, err := d.o.Records.PushDevice(ctx, id)
		if err != nil {
			return fmt.Errorf("pushdevice: read device %s: %w", id, err)
		}
		if !found || rec.Person != c.Person.String() {
			return nil
		}
		gone, err := d.o.Records.DeletePushDevice(ctx, rec)
		if err != nil {
			return fmt.Errorf("pushdevice: end device %s: %w", id, err)
		}
		if gone {
			return nil
		}
	}
	return contended(id)
}

// Remove ends a person's own device from wherever they are, reporting whether
// it was on. Its record stays, marked, until [MaxUnseen] has passed: the browser
// still holds its address and states it at its next load ([OffRemoved]).
func (d *Devices) Remove(ctx context.Context, person uuid.UUID, id string) (bool, error) {
	if !isID(id) {
		return false, nil
	}
	for range tries {
		rec, found, err := d.o.Records.PushDevice(ctx, id)
		if err != nil {
			return false, fmt.Errorf("pushdevice: read device %s: %w", id, err)
		}
		if !found || rec.Person != person.String() || rec.Removed {
			return false, nil
		}
		rec.Removed, rec.Sealed, rec.Groups, rec.SeenAt = true, "", nil, coord.Stored[coord.InPositions]{}
		won, err := d.o.Records.UpdatePushDevice(ctx, rec)
		if err != nil {
			return false, fmt.Errorf("pushdevice: remove device %s: %w", id, err)
		}
		if won {
			log.InfoContext(ctx, "push_device_removed", "device", id, "person", person)
			return true, nil
		}
	}
	return false, contended(id)
}

// contended is a record every write of ours lost its race for: a moment to try
// again in, never an answer about the device.
func contended(id string) error {
	return fmt.Errorf("%w: pushdevice: device %s is being written by somebody else", coord.ErrUnavailable, id)
}
