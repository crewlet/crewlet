package pushdevice

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/webpush"
	"github.com/crewlet/crewlet/internal/webpush/webpushtest"
)

var message = webpush.Message{Payload: []byte(`{"title":"Ada asks"}`), TTL: time.Hour, About: "work:1"}

// clocked is a world whose clock the case moves.
func clocked(t *testing.T) (*world, *time.Time) {
	t.Helper()
	w := newWorld(t)
	now := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	w.options.Now = func() time.Time { return now }
	w.build()
	return w, &now
}

// attempts is how many messages the push service was handed while run ran.
func (w *world) attempts(run func()) int {
	before := len(w.service.Took())
	run()
	return len(w.service.Took()) - before
}

// A MESSAGE GOES TO THE BROWSERS PEOPLE HAVE ON and to no other: not one its
// person removed, which stays in the records to be kept off, nor one that was
// made for another key, which would refuse it.
func TestAMessageGoesToTheBrowsersPeopleHaveOn(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	a, b := browser(t, "a"), browser(t, "b")
	first, removed := w.turnOn(caller(ada, laptop), a), w.turnOn(caller(ada, laptop), b)
	hers := w.turnOn(caller(grey, another), browser(t, "c"))
	if _, err := w.devices.Remove(t.Context(), ada, removed); err != nil {
		t.Fatal(err)
	}
	// A GROUP A NEWER BUILD ADDED is not one this build tells anybody of.
	rec, _ := w.record(first)
	rec.Groups = append(rec.Groups, "a_newer_group")
	if _, err := w.fleet.UpdatePushDevice(t.Context(), rec); err != nil {
		t.Fatal(err)
	}
	on, err := w.devices.On(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	people := map[string]uuid.UUID{}
	for _, to := range on {
		people[to.ID] = to.Person
		if to.AddedAt.IsZero() || to.SeenAt.IsZero() || !slices.Equal(to.Groups, stated(t, a).Groups) {
			t.Errorf("device %s is told %v, added %v, seen %v", to.ID, to.Groups, to.AddedAt, to.SeenAt)
		}
	}
	if len(on) != 2 || people[first] != ada || people[hers] != grey {
		t.Errorf("messages go to %v; want %s for %s and %s for %s", people, first, ada, hers, grey)
	}
	if told := w.tell(first); told != webpush.Delivered {
		t.Fatalf("a message is %s", told)
	}
	took := w.service.Took()
	last := took[len(took)-1]
	if got := string(a.Open(t, last.Body)); got != string(message.Payload) || last.Header.Get("TTL") != "3600" ||
		last.Header.Get("Topic") == "" {
		t.Errorf("the browser was handed %q with %v", got, last.Header)
	}

	w.options.Secret = func(context.Context) (string, error) { return strings.Repeat("another", 8), nil }
	w.build()
	if on, err := w.devices.On(t.Context()); err != nil || len(on) != 0 {
		t.Errorf("under a new key messages go to %d browsers made for the old one, %v", len(on), err)
	}
}

// WHAT A PUSH SERVICE ANSWERS DECIDES WHAT FOLLOWS: a browser it no longer has
// ends, one it asks to slow down for is left alone, and so is the whole service
// while it is down, so an outage costs an attempt a minute and not one for
// every message to everybody.
//
// Mutation: end a device on a refused token, and a node whose clock is hours
// off removes every device in the company; rest a service on a 429, and one
// noisy browser quiets everybody else's; end one just added, and a browser its
// push service does not know yet is off before it was ever told anything.
func TestWhatAPushServiceAnswersDecidesWhatFollows(t *testing.T) {
	t.Parallel()
	const never = 0
	for name, c := range map[string]struct {
		status int
		header http.Header
		told   webpush.Outcome
		// added is a browser turned on only a moment ago; ended is one that is
		// told nothing more; alone and everyone are how long it, and any other of
		// its service, is left alone.
		added, ended    bool
		alone, everyone time.Duration
	}{
		"taken":                   {status: 201, told: webpush.Delivered},
		"no such browser":         {status: 410, told: webpush.Gone, ended: true},
		"never heard of it":       {status: 404, told: webpush.Gone, ended: true},
		"not heard of it yet":     {status: 410, added: true, told: webpush.Retry, alone: time.Minute},
		"a message it won't have": {status: 413, told: webpush.Refused},
		"a request it can't read": {status: 400, told: webpush.Refused},
		"a token it won't take":   {status: 401, told: webpush.Retry, alone: 10 * time.Minute},
		"a token it forbids":      {status: 403, told: webpush.Retry, alone: 10 * time.Minute},
		"slow down":               {status: 429, told: webpush.Retry, alone: time.Minute},
		"slow down for longer": {status: 429, header: http.Header{"Retry-After": {"300"}},
			told: webpush.Retry, alone: 5 * time.Minute},
		"down": {status: 503, told: webpush.Retry, alone: time.Minute, everyone: time.Minute},
		"down for a day": {status: 503, header: http.Header{"Retry-After": {"86400"}},
			told: webpush.Retry, alone: time.Hour, everyone: time.Hour},
	} {
		w, now := clocked(t)
		a, b := w.turnOn(caller(ada, laptop), browser(t, "a")), w.turnOn(caller(grey, another), browser(t, "b"))
		elsewhere := webpushtest.NewBrowser(t, "https://push.example.org/c")
		far := w.turnOn(caller(grey, another), elsewhere)
		to := map[string]To{a: w.to(a), b: w.to(b), far: w.to(far)}
		if age := knownWithin; c.added {
			w.fleet.JumpStoreClock(age - time.Second)
		} else {
			w.fleet.JumpStoreClock(age)
		}
		tells := func(id string) (sent int, told webpush.Outcome) {
			sent = w.attempts(func() { told = w.devices.Tell(t.Context(), to[id], message) })
			return sent, told
		}

		w.service.Status, w.service.Header = c.status, c.header
		if sent, told := tells(a); sent != 1 || told != c.told {
			t.Errorf("%s: the message is %s after %d attempts; want %s", name, told, sent, c.told)
		}
		if _, found := w.record(a); found == c.ended {
			t.Errorf("%s: the browser is still kept %v; want it ended %v", name, found, c.ended)
		}
		w.service.Status, w.service.Header = http.StatusCreated, nil
		if sent, _ := tells(b); (sent == 0) != (c.everyone > never) {
			t.Errorf("%s: another of its service was sent %d; want it left alone %v", name, sent, c.everyone > never)
		}
		if sent, _ := tells(far); sent != 1 {
			t.Errorf("%s: a browser of another service was sent %d, want its message", name, sent)
		}
		if c.ended {
			continue
		}
		*now = now.Add(c.alone - time.Second)
		if sent, _ := tells(a); (sent == 0) != (c.alone > never) {
			t.Errorf("%s: a second before %s is over it was sent %d", name, c.alone, sent)
		}
		*now = now.Add(time.Second)
		if sent, told := tells(a); sent != 1 || told != webpush.Delivered {
			t.Errorf("%s: after %s the next message is %s after %d attempts", name, c.alone, told, sent)
		}
	}
}

// NO ANSWER AT ALL rests the service as an outage does, and a caller that is
// leaving rests nothing: a node stopping would otherwise hold back whatever it
// was about to say.
func TestAMessageCutShortRestsNothing(t *testing.T) {
	t.Parallel()
	w, _ := clocked(t)
	id := w.turnOn(caller(ada, laptop), browser(t, "a"))
	to := w.to(id)
	leaving, leave := context.WithCancel(t.Context())
	leave()
	if told := w.devices.Tell(leaving, to, message); told != webpush.Retry {
		t.Errorf("a message whose caller has left is %s", told)
	}
	if told := w.tell(id); told != webpush.Delivered {
		t.Errorf("the next one is %s", told)
	}

	w.options.Client = &http.Client{Transport: unanswered{}}
	w.build()
	if told := w.devices.Tell(t.Context(), to, message); told != webpush.Retry {
		t.Errorf("a message nobody answered is %s", told)
	}
	if service := "https://push.example.net"; !w.devices.rests(service) || w.devices.rests(id) {
		t.Errorf("no answer rests the service %v, the browser %v; want the service alone",
			w.devices.rests(service), w.devices.rests(id))
	}
}

// A MESSAGE IS JUDGED ON THE DEVICE AS IT STANDS, however long ago the caller
// listed it: a phone removed because it was lost is told nothing more, and a
// browser somebody else has turned on since is told nothing of the first
// person's.
func TestAMessageIsJudgedOnTheDeviceAsItStands(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*world, webpushtest.Browser, string){
		"removed by its person": func(w *world, _ webpushtest.Browser, id string) {
			if removed, err := w.devices.Remove(w.t.Context(), ada, id); err != nil || !removed {
				w.t.Fatalf("remove: %v, %v", removed, err)
			}
		},
		"turned on by somebody else": func(w *world, b webpushtest.Browser, _ string) {
			w.turnOn(caller(grey, another), b)
		},
	} {
		w := newWorld(t)
		b := browser(t, "a")
		id := w.turnOn(caller(ada, laptop), b)
		listed := w.to(id)
		change(w, b, id)
		before, _ := w.record(id)
		sent := w.attempts(func() {
			if told := w.devices.Tell(t.Context(), listed, message); told != webpush.Gone {
				t.Errorf("%s: a message is %s", name, told)
			}
		})
		if after, found := w.record(id); sent != 0 || !found || after.Version != before.Version {
			t.Errorf("%s: %d sent, kept %v at version %d; want nothing sent and the record as it was", name, sent,
				found, after.Version)
		}
	}
}

// AN ADDRESS THAT DOES NOT OPEN HERE sends nothing and ends nothing: it may be
// sealed under a key another node holds, and the sweep ends one that never will.
func TestAnAddressThatDoesNotOpenWaits(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	id := w.turnOn(caller(ada, laptop), browser(t, "a"))
	w.options.Cipher = keyring(t, "k2", "k2")
	w.build()
	sent := w.attempts(func() {
		if told := w.tell(id); told != webpush.Retry {
			t.Errorf("a message to an address sealed under another node's key is %s", told)
		}
	})
	if _, found := w.record(id); sent != 0 || !found {
		t.Errorf("%d sent, still kept %v; want nothing sent and the device kept", sent, found)
	}
}

// unanswered is a network that reaches nobody.
type unanswered struct{}

func (unanswered) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("no route to host")
}

type counted map[string]uint64

func (c counted) Add(name string, n uint64, attrs metrics.Attrs) {
	c[name+" "+attrs["service"]+" "+attrs["outcome"]] += n
}

// EVERY ATTEMPT IS COUNTED BY WHOSE SERVICE IT WENT TO, the first message
// included, and one that was never made is not.
func TestEveryAttemptIsCounted(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	seen := counted{}
	w.options.Metrics = seen
	w.build()
	id := w.turnOn(caller(ada, laptop), browser(t, "a"))
	w.service.Status = http.StatusServiceUnavailable
	to := w.to(id)
	for range 3 {
		w.devices.Tell(t.Context(), to, message)
	}
	const push = metrics.PushMessages
	if len(seen) != 2 || seen[push+" other delivered"] != 1 || seen[push+" other retry"] != 1 {
		t.Errorf("counted %v; want the first message taken and one attempt at a service that is down", seen)
	}
}

func TestAServiceIsNamedByWhoseBrowsersItServes(t *testing.T) {
	t.Parallel()
	for origin, want := range map[string]string{
		"https://fcm.googleapis.com":                "google",
		"https://updates.push.services.mozilla.com": "mozilla",
		"https://web.push.apple.com":                "apple",
		"https://wns2-by3p.notify.windows.com":      "microsoft",
		"https://push.example.net":                  "other",
		"https://fcm.googleapis.com.example.net":    "other",
		"https://not-fcm.googleapis.com":            "other",
		"":                                          "other",
	} {
		if got := serviceName(origin); got != want {
			t.Errorf("%q is %s, want %s", origin, got, want)
		}
	}
}
