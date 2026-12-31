package pushdevice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/session"
	rings "github.com/crewlet/crewlet/internal/keyring"
	"github.com/crewlet/crewlet/internal/personpush"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/webpush"
	"github.com/crewlet/crewlet/internal/webpush/webpushtest"
)

var (
	ada     = uuid.MustParse("01938a6e-7a3e-7cd1-9b2a-0f1e2d3c4b5a")
	grey    = uuid.MustParse("01938a6e-7a3e-7cd1-9b2a-0f1e2d3c4b5b")
	laptop  = uuid.MustParse("01938a6e-7a3e-7cd1-9b2a-0f1e2d3c4b5c")
	another = uuid.MustParse("01938a6e-7a3e-7cd1-9b2a-0f1e2d3c4b5d")
)

const (
	pushSecret = "bm90LWEtcmVhbC1zZWNyZXQtYnV0LWxvbmctZW5vdWdoLWZvci1vbmU="
	external   = "https://crewlet.example.com"
	firefox    = "Mozilla/5.0 (X11; Linux x86_64; rv:162.0) Gecko/20100101 Firefox/162.0"

	// startedAt is where the identity log recorded every session here, and tag the
	// key that each was signed under.
	startedAt = 40
	tag       = "tag-of-k"
)

// rows is this node's identity rows, every person and session alike until a
// case says otherwise, and the keys that it has: whether each lets people in.
type rows struct {
	identity session.Identity
	err      error
	keys     map[string]bool
}

func (r *rows) KeyCounts(tag string) (counts, known bool) {
	counts, known = r.keys[tag]
	return counts, known
}

func (r *rows) Resolve(context.Context, string, string) (session.Identity, error) {
	return r.identity, r.err
}

func signedIn() *rows {
	return &rows{keys: map[string]bool{tag: true}, identity: session.Identity{Applied: startedAt + 10, Generation: 1,
		Person:  session.PersonRow{Found: true, Epoch: 3, Stage: iam.StageActive},
		Session: session.LineageRow{Found: true, Epoch: 3}}}
}

// world is the devices of a company, its people signed in and its push service
// taking every message.
type world struct {
	t       *testing.T
	fleet   *memory.Fleet
	rows    *rows
	service *webpushtest.Service
	secret  int
	options Options
	devices *Devices
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, fleet: memory.NewFleet(), rows: signedIn(),
		service: &webpushtest.Service{Status: http.StatusCreated}}
	w.options = Options{Records: w.fleet, Identity: w.rows, KeyCounts: w.rows.KeyCounts, Cipher: keyring(t, "k1", "k1"), External: external,
		Client: httpxtest.InProcess(t, w.service), Secret: func(context.Context) (string, error) {
			w.secret++
			return pushSecret, nil
		}}
	w.build()
	return w
}

// build is the devices as w.options has them now: another node's, or this one's
// after a restart.
func (w *world) build() {
	w.t.Helper()
	devices, err := New(w.options)
	if err != nil {
		w.t.Fatal(err)
	}
	w.devices = devices
}

func keyring(t *testing.T, active string, ids ...string) secrets.Cipher {
	t.Helper()
	return cipherOver(t, ringOf(active, ids...))
}

// ringOf is a keyring of ids that seals under active.
func ringOf(active string, ids ...string) secrets.Keyring {
	ring := secrets.Keyring{ActiveID: active, Keys: map[string][]byte{}}
	for _, id := range ids {
		key := []byte(strings.Repeat(id, 32))
		ring.Keys[id] = key[:32]
	}
	return ring
}

func cipherOver(t *testing.T, ring rings.Source[secrets.Keyring]) secrets.Cipher {
	t.Helper()
	cipher, err := secrets.NewCipher(ring)
	if err != nil {
		t.Fatal(err)
	}
	return cipher
}

func publicKey(t *testing.T) string {
	t.Helper()
	key, err := webpush.NewKey(pushSecret)
	if err != nil {
		t.Fatal(err)
	}
	return key.Public()
}

// caller is person signed in through lineage, on a proof already old.
func caller(person, lineage uuid.UUID) Caller {
	return Caller{Person: person, Session: coord.PushSession{Lineage: lineage.String(), Epoch: 3, Generation: 1,
		Start: startedAt, KeyTag: tag}}
}

func proved(c Caller) Caller {
	c.Proved = true
	return c
}

func stated(t *testing.T, b webpushtest.Browser, groups ...personpush.Group) Stated {
	t.Helper()
	if len(groups) == 0 {
		groups = []personpush.Group{personpush.GroupNeedsYou, personpush.GroupMessages}
	}
	return Stated{Subscription: webpush.Subscription{Endpoint: b.Endpoint, P256dh: b.P256dh, Auth: b.Auth},
		ServerKey: publicKey(t), Agent: firefox, Groups: groups}
}

func browser(t *testing.T, name string) webpushtest.Browser {
	t.Helper()
	return webpushtest.NewBrowser(t, "https://push.example.net/"+name)
}

// turnOn turns notifications on in b for c.
func (w *world) turnOn(c Caller, b webpushtest.Browser) string {
	w.t.Helper()
	kept, err := w.devices.TurnOn(w.t.Context(), proved(c), stated(w.t, b))
	if err != nil || kept.Off != "" || !kept.Added || !kept.Reached {
		w.t.Fatalf("turn on: %+v, %v", kept, err)
	}
	return kept.ID
}

// keep is b loading the dashboard as c.
func (w *world) keep(c Caller, b webpushtest.Browser) Kept {
	w.t.Helper()
	kept, err := w.devices.Keep(w.t.Context(), c, stated(w.t, b))
	if err != nil {
		w.t.Fatalf("keep: %v", err)
	}
	return kept
}

// on is the ids of the devices person is told on.
func (w *world) on(person uuid.UUID) []string {
	w.t.Helper()
	list, err := w.devices.List(w.t.Context(), person)
	if err != nil {
		w.t.Fatalf("list: %v", err)
	}
	ids := []string{}
	for _, d := range list {
		ids = append(ids, d.ID)
	}
	slices.Sort(ids)
	return ids
}

func (w *world) record(id string) (coord.PushDevice, bool) {
	w.t.Helper()
	rec, found, err := w.fleet.PushDevice(w.t.Context(), id)
	if err != nil {
		w.t.Fatal(err)
	}
	return rec, found
}

// tell hands a device one message, as the duty does.
func (w *world) tell(id string) webpush.Outcome {
	w.t.Helper()
	return w.devices.Tell(w.t.Context(), w.to(id), message)
}

// to is the device by that id as messages go to it.
func (w *world) to(id string) To {
	w.t.Helper()
	on, err := w.devices.On(w.t.Context())
	if err != nil {
		w.t.Fatalf("the devices that are on: %v", err)
	}
	at := slices.IndexFunc(on, func(to To) bool { return to.ID == id })
	if at < 0 {
		w.t.Fatalf("device %s is not among those that are on", id)
	}
	return on[at]
}

func (w *world) sweep() int64 {
	w.t.Helper()
	ended, err := w.devices.Sweep(w.t.Context())
	if err != nil {
		w.t.Fatalf("sweep: %v", err)
	}
	return ended
}

// TURNING IT ON IS SEEN AT ONCE: the first message is the only proof that any
// will arrive, and it is one its browser opens. What names the browser is kept
// sealed.
//
// Mutation: keep the address beside the sealed half, or send no first message.
func TestTurningNotificationsOnTellsTheBrowserAtOnceAndKeepsItsAddressSealed(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := browser(t, "ada-laptop")
	id := w.turnOn(caller(ada, laptop), b)

	took := w.service.Took()
	if len(took) != 1 {
		t.Fatalf("%d messages were sent, want the first one", len(took))
	}
	var said struct {
		Notification struct{ Title, Body, Navigate string } `json:"notification"`
	}
	if err := json.Unmarshal(b.Open(t, took[0].Body), &said); err != nil ||
		said.Notification.Title != "Notifications are on" ||
		said.Notification.Navigate != external+"/dashboard#/inbox" {
		t.Errorf("the browser is told %+v (%v)", said, err)
	}
	rec, found := w.record(id)
	raw, err := json.Marshal(rec)
	if err != nil || !found {
		t.Fatalf("the record: found %v, %v", found, err)
	}
	for _, plain := range []string{b.Endpoint, b.P256dh, b.Auth, "Firefox", "push.example.net"} {
		if bytes.Contains(raw, []byte(plain)) {
			t.Errorf("the record holds %q in the clear: %s", plain, raw)
		}
	}
	list, err := w.devices.List(t.Context(), ada)
	if err != nil || len(list) != 1 {
		t.Fatalf("the list is %+v, %v", list, err)
	}
	d := list[0]
	if d.ID != id || d.Agent != firefox || d.Service != "https://push.example.net" || d.AddedAt.IsZero() ||
		d.SeenAt.IsZero() || !slices.Equal(d.Groups, []personpush.Group{personpush.GroupNeedsYou, personpush.GroupMessages}) {
		t.Errorf("the list shows %+v", d)
	}
}

// WHAT ITS PUSH SERVICE SAYS OF THE FIRST MESSAGE decides whether a browser is
// turned on: its person is told of a refusal now, rather than told nothing later.
// One whose service did not answer is kept, and they are told that it did not.
//
// ONE IT DOES NOT KNOW YET IS ASKED ABOUT AGAIN, for as long as that may last.
//
// Mutation: believe the first 410, and two Chromes in five are refused.
func TestTheFirstMessageDecidesWhetherABrowserIsTurnedOn(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		status  int
		unknown int
		off     Off
		reached bool
		waits   time.Duration
	}{
		"taken":                    {status: http.StatusCreated, reached: true},
		"taken once it is known":   {status: http.StatusCreated, unknown: 21, reached: true, waits: 21 * askAgain},
		"refused once it is known": {status: http.StatusForbidden, unknown: 2, off: OffRefused, waits: 2 * askAgain},
		"never known":              {status: http.StatusGone, off: OffRefused, waits: knownWithin},
		"refused":                  {status: http.StatusForbidden, off: OffRefused},
		"down":                     {status: http.StatusBadGateway},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w, began := newWorld(t), time.Now()
				w.service.Status, w.service.Unknown = c.status, c.unknown
				kept, err := w.devices.TurnOn(t.Context(), proved(caller(ada, laptop)), stated(t, browser(t, "a")))
				if err != nil || kept.Off != c.off || kept.Reached != c.reached {
					t.Errorf("%+v, %v; want off %q, reached %v", kept, err, c.off, c.reached)
				}
				if waited := time.Since(began); waited != c.waits {
					t.Errorf("answered after %s, want %s", waited, c.waits)
				}
				if on := len(w.on(ada)) == 1; on != (c.off == "") {
					t.Errorf("the device is kept: %v", on)
				}
			})
		})
	}
}

// A PRESS WHOSE PAGE HAS LEFT TURNS NOTHING ON: the page kept no note of it, and
// shows the browser off when it is next opened. One that was on already stays so.
//
// Mutation: keep it, and a browser is told things its own page says it is not;
// believe a 410 cut short, or end whatever was pressed in, and a second press
// turns off a browser that was on.
func TestAPressWhosePageHasLeftTurnsNothingOn(t *testing.T) {
	t.Parallel()
	silent := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	for name, meanwhile := range map[string]func(*world){
		"not known yet": func(w *world) { w.service.Unknown = math.MaxInt },
		"not answered":  func(w *world) { w.options.Client = httpxtest.InProcess(w.t, silent) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newWorld(t)
				was := w.turnOn(caller(ada, laptop), browser(t, "on"))
				meanwhile(w)
				w.build()
				for _, b := range []string{"on", "new"} {
					// BETWEEN TWO ASKS, so that the wait is what it cuts short.
					page, left := context.WithTimeout(t.Context(), 3*time.Second+askAgain/2)
					_, err := w.devices.TurnOn(page, proved(caller(ada, laptop)), stated(t, browser(t, b)))
					left()
					if on := w.on(ada); !slices.Equal(on, []string{was}) {
						t.Errorf("after a press in the browser that is %s (%v), %v are on; want the first alone", b, err, on)
					}
				}
			})
		})
	}
}

// A LOAD CONFIRMS A DEVICE, MOVES IT TO THE SESSION IT CAME FROM AND SAYS
// NOTHING ON IT: signing in again must not lose it, and a step-up ends the
// session it was turned on from.
//
// Mutation: carry the old session, and the step-up ends the device.
func TestALoadKeepsADeviceOnUnderItsNewSession(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := browser(t, "a")
	id := w.turnOn(caller(ada, laptop), b)
	first, _ := w.record(id)
	w.fleet.JumpStoreClock(time.Hour)

	kept, err := w.devices.Keep(t.Context(), caller(ada, another), stated(t, b, personpush.GroupFinished))
	if err != nil || kept.ID != id || kept.Off != "" || kept.Added {
		t.Fatalf("a load answers %+v, %v; want it on, and not as one added", kept, err)
	}
	now, _ := w.record(id)
	if now.Session.Lineage != another.String() || !slices.Equal(now.Groups, []string{"finished"}) ||
		!now.AddedAt.Equal(first.AddedAt) || !first.SeenAt.Before(now.SeenAt) {
		t.Errorf("after a load the record is %+v, from %+v", now, first)
	}
	if n := len(w.service.Took()); n != 1 {
		t.Errorf("%d messages were sent, want the first one alone", n)
	}
}

// ONLY A FRESH PROOF ADDS A DEVICE AT A LOAD: a browser with a stolen cookie
// states whatever it likes, and what it added would outlive the cookie. A device
// kept from before a sign-out everywhere is added again, not confirmed.
//
// Mutation: confirm across an epoch, or a generation, and the stolen browser
// signed out everywhere is told again.
func TestALoadAddsADeviceOnlyOnAFreshProof(t *testing.T) {
	t.Parallel()
	moved := func(change func(*coord.PushSession)) Caller {
		c := caller(ada, another)
		change(&c.Session)
		return c
	}
	for name, c := range map[string]struct {
		known  bool
		caller Caller
	}{
		"nothing on record": {false, caller(ada, another)},
		"signed out everywhere since": {true, moved(func(s *coord.PushSession) {
			s.Epoch = 4
		})},
		"every session of the company ended since": {true, moved(func(s *coord.PushSession) {
			s.Generation = 2
		})},
	} {
		w := newWorld(t)
		b := browser(t, "a")
		if c.known {
			w.turnOn(caller(ada, laptop), b)
		}
		if kept := w.keep(c.caller, b); kept.Off != OffEnded || kept.ID != "" {
			t.Errorf("%s: a load on an old proof answers %+v, want it off", name, kept)
		}
		w.fleet.JumpStoreClock(time.Hour)
		if kept := w.keep(proved(c.caller), b); kept.Off != "" || !kept.Added {
			t.Errorf("%s: a load on a fresh proof answers %+v, want it added", name, kept)
		}
		if rec, _ := w.record(idOf(b.Endpoint)); !rec.AddedAt.Equal(rec.SeenAt) {
			t.Errorf("%s: added again it says it was added %v and seen %v", name, rec.AddedAt, rec.SeenAt)
		}
	}
}

// WHATEVER HAPPENS AFTER A REMOVAL, THE BROWSER STAYS OFF: what ends every
// session of a person's, and what makes the company's push key a new one, ends
// no removal. Only the person themselves going does, and leaves nothing of them.
//
// Mutation: end a removal as a device ends, and signing out everywhere after it
// lets the browser back on at its next sign-in.
func TestARemovalOutlivesWhateverEndsADevice(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		since     func(*world, *Caller)
		forgotten bool
	}{
		"signed out there":      {func(w *world, _ *Caller) { w.rows.identity.Session.Ended = true }, false},
		"signed out everywhere": {func(w *world, c *Caller) { w.rows.identity.Person.Epoch, c.Session.Epoch = 4, 4 }, false},
		"every session of the company ended": {func(w *world, c *Caller) {
			w.rows.identity.Generation, c.Session.Generation = 2, 2
		}, false},
		"suspended": {func(w *world, _ *Caller) { w.rows.identity.Person.Stage = iam.StageSuspended }, false},
		"a new push key": {func(w *world, _ *Caller) {
			w.options.Secret = func(context.Context) (string, error) { return strings.Repeat("another", 8), nil }
			w.build()
		}, false},
		"the person removed": {func(w *world, _ *Caller) {
			w.rows.identity.Person, w.rows.identity.Session = session.PersonRow{}, session.LineageRow{}
		}, true},
		"every session ended, then the person removed": {func(w *world, _ *Caller) {
			w.rows.identity = session.Identity{Applied: startedAt + 10, Generation: 2}
		}, true},
	} {
		w := newWorld(t)
		b := browser(t, "a")
		id := w.turnOn(caller(ada, laptop), b)
		if gone, err := w.devices.Remove(t.Context(), ada, id); err != nil || !gone {
			t.Fatalf("remove: %v, %v", gone, err)
		}
		next := proved(caller(ada, another))
		c.since(w, &next)
		ended := w.sweep()
		if _, found := w.record(id); found == c.forgotten || ended == 1 != c.forgotten {
			t.Errorf("%s: the sweep ended %d, still remembered %v; want it forgotten: %v", name, ended, found, c.forgotten)
		}
		if c.forgotten {
			continue
		}
		if kept := w.keep(next, b); kept.Off != OffRemoved {
			t.Errorf("%s: the removed browser's next load answers %+v", name, kept)
		}
	}
}

// REMOVED FROM ANOTHER DEVICE, A BROWSER STAYS OFF, whatever it states and
// however fresh its person's proof, until they turn it on there again.
//
// Mutation: forget the record at the removal, and the next sign-in there brings
// the device back.
func TestARemovedDeviceStaysOffUntilItIsTurnedOnThereAgain(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := browser(t, "a")
	id := w.turnOn(caller(ada, laptop), b)
	if gone, err := w.devices.Remove(t.Context(), grey, id); err != nil || gone {
		t.Fatalf("somebody else removing it: %v, %v; want nothing removed", gone, err)
	}
	if gone, err := w.devices.Remove(t.Context(), ada, id); err != nil || !gone {
		t.Fatalf("removing it: %v, %v", gone, err)
	}
	if on := w.on(ada); len(on) != 0 {
		t.Errorf("a removed device is listed: %q", on)
	}
	if kept := w.keep(proved(caller(ada, another)), b); kept.Off != OffRemoved {
		t.Errorf("a removed device's load answers %+v", kept)
	}
	if gone, err := w.devices.Remove(t.Context(), ada, id); err != nil || gone {
		t.Errorf("removing it again: %v, %v; want nothing removed", gone, err)
	}
	if again := w.turnOn(caller(ada, another), b); again != id || len(w.on(ada)) != 1 {
		t.Errorf("turned on again it is %s, want %s", again, id)
	}
}

// meanwhile runs once, as another request landing between a write's read of a
// device and the write itself.
type meanwhile struct {
	*memory.Fleet
	run func()
}

func (m *meanwhile) PushDevice(ctx context.Context, id string) (coord.PushDevice, bool, error) {
	rec, found, err := m.Fleet.PushDevice(ctx, id)
	if run := m.run; run != nil {
		m.run = nil
		run()
	}
	return rec, found, err
}

// A REMOVAL IS NEVER WRITTEN OVER by a load that read the device before it.
//
// Mutation: decide a load before the write's loop, and the load puts it back.
func TestARemovalLandingDuringALoadStands(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := browser(t, "a")
	id := w.turnOn(caller(ada, laptop), b)
	racing := &meanwhile{Fleet: w.fleet}
	racing.run = func() {
		if gone, err := w.devices.Remove(t.Context(), ada, id); err != nil || !gone {
			t.Errorf("the removal: %v, %v", gone, err)
		}
	}
	w.options.Records = racing
	loading, err := New(w.options)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := loading.Keep(t.Context(), caller(ada, laptop), stated(t, b))
	if err != nil || kept.Off != OffRemoved {
		t.Errorf("the load answers %+v, %v; want it removed", kept, err)
	}
	if on := w.on(ada); len(on) != 0 {
		t.Errorf("the removed device is on: %q", on)
	}
}

// A BROWSER IS TOLD ONLY WHAT WAITS ON WHOEVER USES IT: the next person to load
// the dashboard there ends the last one's device and is given none they did not
// ask for, and turning it on takes it over.
//
// Mutation: let a fresh proof take a browser over at a load, and signing in on a
// colleague's laptop turns notifications on there.
func TestABrowserIsTheDeviceOfOnePersonAtMost(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := browser(t, "shared")
	w.turnOn(caller(ada, laptop), b)
	if kept := w.keep(proved(caller(grey, another)), b); kept.Off != OffEnded {
		t.Errorf("somebody else's load answers %+v", kept)
	}
	if len(w.on(ada)) != 0 || len(w.on(grey)) != 0 {
		t.Errorf("after it ada is told on %q and grey on %q, want neither", w.on(ada), w.on(grey))
	}
	id := w.turnOn(caller(ada, laptop), b)
	if taken := w.turnOn(caller(grey, another), b); taken != id {
		t.Errorf("one browser is two devices: %s and %s", id, taken)
	}
	if len(w.on(ada)) != 0 || !slices.Equal(w.on(grey), []string{id}) {
		t.Errorf("taken over, ada is told on %q and grey on %q", w.on(ada), w.on(grey))
	}
}

// A PERSON IS TOLD ON SO MANY DEVICES AT MOST, counting neither the ones that are
// over nor the ones they removed, and what they removed is bounded too. At a load
// nobody asked for anything, so nothing is refused.
func TestAPersonHasSoManyDevicesAtMost(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	var ids []string
	for i := range MaxDevices {
		ids = append(ids, w.turnOn(caller(ada, laptop), browser(t, fmt.Sprintf("d%d", i))))
	}
	one := browser(t, "one-more")
	if _, err := w.devices.TurnOn(t.Context(), proved(caller(ada, laptop)), stated(t, one)); !errors.Is(err, ErrTooMany) {
		t.Errorf("one more: %v, want it refused", err)
	}
	if kept := w.keep(proved(caller(ada, laptop)), one); kept.Off != OffEnded {
		t.Errorf("one more at a load answers %+v, want it off", kept)
	}
	if kept := w.keep(caller(ada, laptop), browser(t, "d0")); kept.Off != "" {
		t.Errorf("a device on already answers %+v at the bound, want it on", kept)
	}
	w.turnOn(caller(grey, another), browser(t, "greys"))

	// REMOVING AND ADDING, OVER AND OVER, keeps only so many removals.
	for i := range MaxDevices + 3 {
		if gone, err := w.devices.Remove(t.Context(), ada, ids[0]); err != nil || !gone {
			t.Fatalf("remove %d: %v, %v", i, gone, err)
		}
		w.fleet.JumpStoreClock(time.Minute)
		ids = append(ids[1:], w.turnOn(caller(ada, laptop), browser(t, fmt.Sprintf("again%d", i))))
	}
	all, err := w.fleet.ListPushDevices(t.Context())
	if err != nil || len(all) != 2*MaxDevices+1 {
		t.Errorf("%d records, %v; want ada's %d devices, as many removals, and grey's one", len(all), err, MaxDevices)
	}
	if _, found := w.record(idOf("https://push.example.net/d0")); found {
		t.Error("the oldest removal is kept, and a later one was dropped")
	}

	// SIGNED OUT EVERYWHERE, the old ones are over before any sweep, and a new
	// one has room.
	w.rows.identity.Person.Epoch = 4
	w.rows.identity.Session.Epoch = 4
	fresh := caller(ada, another)
	fresh.Session.Epoch = 4
	if id := w.turnOn(fresh, one); !slices.Equal(w.on(ada), []string{id}) {
		t.Errorf("after signing out everywhere ada is told on %q, want the new one alone", w.on(ada))
	}
}

// A DEVICE ENDS WITH WHATEVER ENDS ITS SESSION SOONER, NEVER WITH ITS DEADLINE,
// and never because a node cannot say: a phone's session runs out most nights,
// and a node restarting is behind for a while. A MESSAGE GOES ONLY WHERE THE
// NODE CAN SAY THE DEVICE IS ON: whatever it cannot vouch for waits.
//
// Mutation: read a session that is gone as ended, and every phone goes quiet a
// week after its last sign-in; read a node behind as an end, and a restart ends
// every device in the company; or send where it cannot say, and a phone signed
// out of is told what the company says until this node hears of it. Leave the key
// out, and whoever had it is told as well, under a number that no end reaches.
func TestADeviceEndsWithItsSessionAndNotWithItsDeadline(t *testing.T) {
	t.Parallel()
	const on, over, unsaid = webpush.Delivered, webpush.Gone, webpush.Retry
	for name, c := range map[string]struct {
		change func(*rows)
		told   webpush.Outcome
	}{
		"signed in":           {func(*rows) {}, on},
		"the session ran out": {func(r *rows) { r.identity.Session = session.LineageRow{} }, on},
		"signed out there":    {func(r *rows) { r.identity.Session.Ended = true }, over},
		"signed out everywhere": {func(r *rows) {
			r.identity.Person.Epoch = 4
		}, over},
		"signed out everywhere, its session's row gone": {func(r *rows) {
			r.identity.Person.Epoch, r.identity.Session = 4, session.LineageRow{}
		}, over},
		"every session of the company ended": {func(r *rows) { r.identity.Generation = 2 }, over},
		"the key of its session ended":       {func(r *rows) { r.keys[tag] = false }, over},
		"the person suspended":               {func(r *rows) { r.identity.Person.Stage = iam.StageSuspended }, over},
		"the person removed": {func(r *rows) {
			r.identity.Person, r.identity.Session = session.PersonRow{}, session.LineageRow{}
		}, over},
		"a node that has not applied the sign-in": {func(r *rows) {
			r.identity.Applied, r.identity.Session = startedAt-1, session.LineageRow{}
		}, unsaid},
		"a node that has not applied the person": {func(r *rows) {
			r.identity = session.Identity{Applied: startedAt - 1}
		}, unsaid},
		"a node without the key of its session": {func(r *rows) { delete(r.keys, tag) }, unsaid},
		"a node stalled": {func(r *rows) {
			r.identity.Session.Ended, r.identity.Lag = true, statelog.StallGrace+time.Second
		}, unsaid},
		"a node holding a record it cannot read": {func(r *rows) {
			r.identity.Session.Ended, r.identity.Deferred = true, true
		}, unsaid},
		"rows that cannot be read whole": {func(r *rows) {
			r.identity.Session.Ended, r.err = true, errors.New("no estate")
		}, unsaid},
	} {
		w := newWorld(t)
		id := w.turnOn(caller(ada, laptop), browser(t, "a"))
		c := struct {
			change func(*rows)
			told   webpush.Outcome
			over   bool
		}{c.change, c.told, c.told == over}
		c.change(w.rows)
		before := len(w.service.Took())
		if told := w.tell(id); told != c.told || (len(w.service.Took()) > before) != (c.told == on) {
			t.Errorf("%s: a message is %s, %d sent; want %s", name, told, len(w.service.Took())-before, c.told)
		}
		if listed := len(w.on(ada)) == 1; listed == c.over {
			t.Errorf("%s: listed %v, over %v", name, listed, c.over)
		}
		ended := w.sweep()
		if _, found := w.record(id); found == c.over || ended == 1 != c.over {
			t.Errorf("%s: the sweep ended %d, still there %v; want it over: %v", name, ended, found, c.over)
		}
	}
}

// A COMPANY WHOSE PUSH KEY IS NEW reaches none of the devices made for the old
// one: each is over, and its browser is told to subscribe again.
func TestADeviceMadeForAnotherServerKeyIsOver(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := browser(t, "a")
	w.turnOn(caller(ada, laptop), b)
	w.options.Secret = func(context.Context) (string, error) { return strings.Repeat("another", 8), nil }
	w.build()
	if on := w.on(ada); len(on) != 0 {
		t.Errorf("a device of the old key is listed: %q", on)
	}
	if kept := w.keep(caller(ada, laptop), b); kept.Off != OffServerKey {
		t.Errorf("its load answers %+v, want it told to subscribe again", kept)
	}
	if ended := w.sweep(); ended != 1 {
		t.Errorf("the sweep ended %d, want the one device", ended)
	}
}

// A BROWSER NOBODY HAS OPENED THE DASHBOARD IN FOR [MaxUnseen] IS FORGOTTEN, and
// so is a removal, each counted on the register's clock from when it was last
// seen or removed.
//
// Mutation: count from when it was added, and a device in daily use ends after
// three months.
func TestADeviceUnseenForMonthsIsForgotten(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	seen, unseen, removed := browser(t, "seen"), browser(t, "unseen"), browser(t, "removed")
	w.turnOn(caller(ada, laptop), seen)
	w.turnOn(caller(ada, laptop), unseen)
	id := w.turnOn(caller(ada, laptop), removed)
	w.fleet.JumpStoreClock(time.Hour)
	w.keep(caller(ada, laptop), seen)
	if gone, err := w.devices.Remove(t.Context(), ada, id); err != nil || !gone {
		t.Fatalf("remove: %v, %v", gone, err)
	}
	for _, step := range []struct {
		jump time.Duration
		left int
	}{{MaxUnseen - time.Hour - time.Second, 3}, {time.Second, 2}, {time.Hour, 0}} {
		w.fleet.JumpStoreClock(step.jump)
		w.sweep()
		if all, err := w.fleet.ListPushDevices(t.Context()); err != nil || len(all) != step.left {
			t.Errorf("%s later %d records are left (%v), want %d", step.jump, len(all), err, step.left)
		}
	}
}

// A KEYRING KEY CAN BE RETIRED once the sweep has run: every device is sealed
// again under the active one, and is otherwise as it was. A device sealed under a
// key this node has not been given is left to a node that has it; one whose key
// is here and does not open it is over.
func TestTheSweepSealsEveryDeviceUnderTheActiveKey(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	id := w.turnOn(caller(ada, laptop), browser(t, "a"))
	before, _ := w.record(id)
	w.fleet.JumpStoreClock(time.Hour)

	w.options.Cipher = keyring(t, "k2", "k2")
	w.build()
	if ended := w.sweep(); ended != 0 {
		t.Fatalf("a node without its key ended the device")
	}
	if rec, _ := w.record(id); rec.Sealed != before.Sealed {
		t.Fatal("a node without its key wrote the device")
	}

	ring := rings.NewLive(ringOf("k1", "k1"))
	w.options.Cipher = cipherOver(t, ring)
	w.build()
	ring.Replace(ringOf("k2", "k1", "k2")) // The node runs on as the next key comes into use.
	if ended := w.sweep(); ended != 0 {
		t.Fatalf("sealing again ended %d", ended)
	}
	rec, _ := w.record(id)
	if key, ok := secrets.EnvelopeKeyID(rec.Sealed); !ok || key != "k2" || !rec.SeenAt.Equal(before.SeenAt) ||
		!rec.AddedAt.Equal(before.AddedAt) {
		t.Errorf("sealed again it is under %q, seen %v; want k2 and %v", key, rec.SeenAt, before.SeenAt)
	}
	w.options.Cipher = keyring(t, "k2", "k2")
	w.build()
	if list, err := w.devices.List(t.Context(), ada); err != nil || len(list) != 1 || list[0].Agent != firefox {
		t.Errorf("once the old key is gone the list is %+v, %v", list, err)
	}
	again := w.sweep()
	if now, _ := w.record(id); again != 0 || now.Version != rec.Version {
		t.Errorf("a sweep with nothing to do wrote the device")
	}

	// ANOTHER PERSON'S SEALED HALF under this one's name opens on neither.
	rec.Sealed = before.Sealed
	rec.Person = grey.String()
	if won, err := w.fleet.UpdatePushDevice(t.Context(), rec); err != nil || !won {
		t.Fatalf("move the sealed half: %v, %v", won, err)
	}
	w.options.Cipher = keyring(t, "k2", "k1", "k2")
	w.build()
	if ended := w.sweep(); ended != 1 {
		t.Errorf("a device whose address does not open was left: %d ended", ended)
	}
}

// THE WIDEST DEVICE A BROWSER CAN STATE IS KEPT: its record's bound is the one
// coord.MaxPushDeviceSealedBytes says, so no push service's long address is
// refused at the write.
func TestTheWidestDeviceFitsItsRecord(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.options.Cipher = keyring(t, strings.Repeat("k", 128), strings.Repeat("k", 128))
	w.build()
	const prefix = "https://push.example.net/"
	b := webpushtest.NewBrowser(t, prefix+strings.Repeat(`"`, 2048-len(prefix)))
	s := stated(t, b, personpush.Groups()...)
	s.Agent = strings.Repeat(`\`, maxAgentBytes+1)
	kept, err := w.devices.TurnOn(t.Context(), proved(caller(ada, laptop)), s)
	if err != nil || kept.Off != "" {
		t.Fatalf("the widest device: %+v, %v", kept, err)
	}
	rec, _ := w.record(kept.ID)
	if len(rec.Sealed) > coord.MaxPushDeviceSealedBytes || len(rec.Sealed) < coord.MaxPushDeviceSealedBytes*3/4 {
		t.Errorf("its sealed half is %d bytes of the %d a record allows", len(rec.Sealed), coord.MaxPushDeviceSealedBytes)
	}
}

// WHAT NO DASHBOARD STATES IS REFUSED and leaves nothing.
func TestAStatementNoDashboardMakesIsRefused(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	good := stated(t, browser(t, "a"))
	for name, c := range map[string]struct {
		change func(*Stated)
		want   error
	}{
		"another scheme": {func(s *Stated) {
			s.Subscription.Endpoint = "http://push.example.net/a"
		}, webpush.ErrInvalidSubscription},
		"no group":           {func(s *Stated) { s.Groups = nil }, ErrInvalid},
		"a group of its own": {func(s *Stated) { s.Groups = []personpush.Group{"everything"} }, ErrInvalid},
		"a group twice": {func(s *Stated) {
			s.Groups = []personpush.Group{personpush.GroupMessages, personpush.GroupMessages}
		}, ErrInvalid},
	} {
		s := good
		c.change(&s)
		if _, err := w.devices.TurnOn(t.Context(), proved(caller(ada, laptop)), s); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	old := good
	old.ServerKey = strings.Repeat("A", 87)
	kept, err := w.devices.TurnOn(t.Context(), proved(caller(ada, laptop)), old)
	if err != nil || kept.Off != OffServerKey {
		t.Errorf("another server key: %+v, %v", kept, err)
	}
	if all, err := w.fleet.ListPushDevices(t.Context()); err != nil || len(all) != 0 || len(w.service.Took()) != 0 {
		t.Errorf("refused statements left %+v (%v) and sent %d", all, err, len(w.service.Took()))
	}
}

// A NODE WITH NO HTTPS ADDRESS TURNS NONE ON AND MINTS NO KEY, and still ends the
// devices that are over: a push service takes a message only from a sender with
// one.
func TestWithoutAnHTTPSAddressNoDeviceIsTurnedOn(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	id := w.turnOn(caller(ada, laptop), browser(t, "a"))
	w.secret = 0
	for _, address := range []string{"", "http://localhost:8080"} {
		w.options.External = address
		w.build()
		if w.devices.Available() {
			t.Errorf("%q: it says it can send", address)
		}
		_, err := w.devices.TurnOn(t.Context(), proved(caller(ada, laptop)), stated(t, browser(t, "b")))
		if !errors.Is(err, ErrUnavailable) {
			t.Errorf("%q: turning one on: %v", address, err)
		}
		if _, err := w.devices.ServerKey(t.Context()); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%q: its key: %v", address, err)
		}
	}
	if !slices.Equal(w.on(ada), []string{id}) || w.sweep() != 0 {
		t.Error("a device made for a key this node does not know was ended")
	}
	w.rows.identity.Session.Ended = true
	if ended := w.sweep(); ended != 1 || w.secret != 0 {
		t.Errorf("the sweep ended %d and asked for the key %d times; want one, and none", ended, w.secret)
	}
}

// THE COMPANY'S KEY IS READ ONCE, and a failure to read it is not remembered.
func TestAFailedKeyReadIsTriedAgainAndASettledOneKept(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	asked := 0
	w.options.Secret = func(context.Context) (string, error) {
		if asked++; asked == 1 {
			return "", coord.ErrUnavailable
		}
		return pushSecret, nil
	}
	w.build()
	if _, err := w.devices.ServerKey(t.Context()); !errors.Is(err, coord.ErrUnavailable) {
		t.Errorf("a store that did not answer: %v", err)
	}
	for range 2 {
		if key, err := w.devices.ServerKey(t.Context()); err != nil || key != publicKey(t) {
			t.Errorf("the key is %q, %v", key, err)
		}
	}
	if asked != 2 {
		t.Errorf("the secret was read %d times, want twice", asked)
	}
}
