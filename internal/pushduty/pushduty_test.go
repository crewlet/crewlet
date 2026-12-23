package pushduty

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/personpush"
	"github.com/crewlet/crewlet/internal/presence"
	"github.com/crewlet/crewlet/internal/pushdevice"
	"github.com/crewlet/crewlet/internal/webpush"
)

const external = "https://crewlet.example.com"

var (
	ada  = uuid.MustParse("01938a6e-7a3e-7cd1-9b2a-0f1e2d3c4b5a")
	grey = uuid.MustParse("01938a6e-7a3e-7cd1-9b2a-0f1e2d3c4b5b")

	// began is when every case begins; ada turned her laptop on a day before.
	began = time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
)

// world is people with devices, what waits on them, and a clock the case moves.
type world struct {
	t   *testing.T
	now time.Time

	records records
	devices *devices
	waits   map[uuid.UUID]*waiting
	used    map[uuid.UUID]time.Time
	who     map[uuid.UUID]iam.Resolution
	unheard bool

	options Options
	duty    *Duty
}

// waiting is what waits on one person: the case changes it between looks.
type waiting struct {
	items []personpush.Item
	// failed is each part that does not answer, and short each that holds more
	// than it answered.
	failed, short []personpush.Source
	quiet         time.Time
	quietErr, err error
	read          []personpush.Source
}

// newWorld is ada with a laptop on, which takes everything, and nothing waiting:
// her first look is behind her.
func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, now: began, records: records{Fleet: memory.NewFleet()},
		devices: &devices{answers: map[string]webpush.Outcome{}}, waits: map[uuid.UUID]*waiting{ada: {}, grey: {}},
		used: map[uuid.UUID]time.Time{}, who: map[uuid.UUID]iam.Resolution{}}
	w.turnOn("laptop", ada, personpush.Groups()...)
	w.options = Options{Devices: w.devices, Waits: w, People: w, As: w.as, Records: &w.records, External: external,
		Claim: always, Now: func() time.Time { return w.now }}
	w.holder()
	w.told()
	return w
}

// always is a lease nobody else wants.
func always(context.Context) (bool, error) { return true, nil }

// holder is the duty on another node, or on this one after a restart.
func (w *world) holder() {
	w.t.Helper()
	duty, err := New(w.options)
	if err != nil {
		w.t.Fatal(err)
	}
	w.duty = duty
}

func (w *world) turnOn(id string, person uuid.UUID, groups ...personpush.Group) {
	w.devices.on = append(w.devices.on, pushdevice.To{ID: id, Person: person, Groups: groups,
		AddedAt: w.now.Add(-24 * time.Hour), SeenAt: w.now})
}

// told is what a look tells, each as "device: title".
func (w *world) told() []string {
	w.t.Helper()
	w.devices.told = nil
	if err := w.duty.Step(w.t.Context()); err != nil {
		w.t.Fatalf("a step: %v", err)
	}
	var out []string
	for _, m := range w.devices.told {
		out = append(out, m.device+": "+m.Title)
	}
	slices.Sort(out)
	return out
}

// after is what a look some time later tells.
func (w *world) after(d time.Duration) []string {
	w.t.Helper()
	w.now = w.now.Add(d)
	return w.told()
}

// next is what the next look tells.
func (w *world) next() []string { w.t.Helper(); return w.after(Tick) }

func (w *world) want(what string, got []string, want ...string) {
	w.t.Helper()
	if !slices.Equal(got, want) {
		w.t.Errorf("%s: told %q, want %q", what, got, want)
	}
}

// wait puts items among what waits on ada, each in the place of the one of its
// name.
func (w *world) wait(items ...personpush.Item) {
	for _, item := range items {
		w.settle(item)
		w.waits[ada].items = append(w.waits[ada].items, item)
	}
}

func (w *world) settle(item personpush.Item) {
	of := w.waits[ada]
	of.items = slices.DeleteFunc(of.items, func(i personpush.Item) bool { return i.Key() == item.Key() })
}

// ask is a question put to ada, which says when.
func ask(id string, at time.Time) personpush.Item {
	return personpush.Item{Source: personpush.SourceAsks, ID: id, Group: personpush.GroupNeedsYou, At: at,
		Title: "asks " + id, Text: "Which one?", Open: "#/inbox/ask/" + id}
}

// room is a place in the chat, dated by its newest message.
func room(id string, at time.Time) personpush.Item {
	return personpush.Item{Source: personpush.SourceChat, ID: id, Group: personpush.GroupMessages, At: at,
		Title: "room " + id, Open: "#/chatlet/" + id}
}

// limit is a spent limit, which does not say when.
func limit(id string, mark int64) personpush.Item {
	return personpush.Item{Source: personpush.SourceBudgets, ID: id, Group: personpush.GroupNeedsYou, Mark: mark,
		Title: "limit " + id, Open: "#/inbox/seat/" + id}
}

func (w *world) PersonWaits(ctx context.Context, without ...personpush.Source) (personpush.Waits, error) {
	who, _ := iam.From(ctx)
	of := w.waits[who.ID]
	if of.err != nil {
		return personpush.Waits{}, of.err
	}
	var out personpush.Waits
	of.read = nil
	for _, src := range personpush.Sources() {
		switch {
		case slices.Contains(without, src):
			out.Partial = append(out.Partial, personpush.Partial{Source: src, Err: personpush.ErrLeftOut})
			continue
		case slices.Contains(of.failed, src):
			out.Partial = append(out.Partial, personpush.Partial{Source: src, Err: errors.New("no answer")})
			continue
		case slices.Contains(of.short, src):
			out.Partial = append(out.Partial, personpush.Partial{Source: src})
		}
		of.read = append(of.read, src)
		for _, item := range of.items {
			if item.Source == src {
				out.Items = append(out.Items, item)
			}
		}
	}
	return out, nil
}

func (w *world) PersonQuiet(ctx context.Context) (time.Time, error) {
	who, _ := iam.From(ctx)
	return w.waits[who.ID].quiet, w.waits[who.ID].quietErr
}

func (w *world) LastUse(person uuid.UUID) (time.Time, error) {
	if w.unheard {
		return time.Time{}, presence.ErrNotHeardYet
	}
	return w.used[person], nil
}

func (w *world) as(_ context.Context, person uuid.UUID) (iam.Principal, iam.Resolution) {
	if resolved, set := w.who[person]; set {
		return iam.Principal{}, resolved
	}
	return iam.Principal{ID: person, Kind: iam.KindPerson, Seat: "a-seat"}, iam.Resolved
}

// record is what ada was told, as the store has it.
func (w *world) record() (coord.PushTold, bool) {
	w.t.Helper()
	all, err := w.records.ListPushTold(w.t.Context())
	if err != nil {
		w.t.Fatal(err)
	}
	for _, told := range all {
		if told.Person == ada.String() {
			return told, true
		}
	}
	return coord.PushTold{}, false
}

// records is the store, whose writes, or whose reads, fail while the case says so.
type records struct {
	*memory.Fleet
	down, unread error
}

func (r *records) ListPushTold(ctx context.Context) ([]coord.PushTold, error) {
	if r.unread != nil {
		return nil, r.unread
	}
	return r.Fleet.ListPushTold(ctx)
}

func (r *records) PutPushTold(ctx context.Context, told coord.PushTold) (coord.PushTold, bool, error) {
	if r.down != nil {
		return coord.PushTold{}, false, r.down
	}
	return r.Fleet.PutPushTold(ctx, told)
}

// message is one message a device was handed, as its browser reads it.
type message struct {
	device                     string
	Title, Body, Navigate, Tag string
	Timestamp                  int64
	Renotify                   bool
	about                      string
	ttl                        time.Duration
}

// devices is the browsers people have on, and what each answers: it took the
// message, unless the case says otherwise.
type devices struct {
	on []pushdevice.To

	mu      sync.Mutex
	answers map[string]webpush.Outcome
	told    []message
}

func (d *devices) On(context.Context) ([]pushdevice.To, error) { return slices.Clone(d.on), nil }

func (d *devices) Tell(_ context.Context, to pushdevice.To, m webpush.Message) webpush.Outcome {
	d.mu.Lock()
	defer d.mu.Unlock()
	if answer, set := d.answers[to.ID]; set {
		return answer
	}
	var read struct {
		Notification message `json:"notification"`
	}
	if err := json.Unmarshal(m.Payload, &read); err != nil {
		return webpush.Refused
	}
	read.Notification.device, read.Notification.about, read.Notification.ttl = to.ID, m.About, m.TTL
	d.told = append(d.told, read.Notification)
	return webpush.Delivered
}

// A THING IS NEWS ONCE, and again each time it has something new to say: a
// room's next message, a limit raised and spent again.
//
// Mutation: compare neither the instant nor the mark, and a busy room rings
// once in its life; tell whatever waits, and it rings at every look.
func TestAThingIsToldOnceAndAgainWhenItSaysMore(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.wait(room("ops", w.now), limit("dev", 100))
	w.want("both new", w.next(), "laptop: limit dev", "laptop: room ops")
	kept, _ := w.record()
	w.want("nothing since", w.next())
	w.want("nothing for an hour", w.after(time.Hour))
	if still, _ := w.record(); still.Version != kept.Version {
		t.Error("a look that found nothing new wrote the record again")
	}
	w.wait(room("ops", w.now), limit("dev", 200))
	w.want("both say more", w.next(), "laptop: limit dev", "laptop: room ops")
	w.wait(room("ops", w.now.Add(-time.Minute)), limit("dev", 100))
	w.want("a message taken back, a limit put back", w.next())

	// THEY SAW ALL OF THAT, and what each says next is new since.
	w.used[ada] = w.now
	w.want("using a dashboard", w.next())
	w.now = w.now.Add(time.Hour)
	w.wait(room("ops", w.now), limit("dev", 300))
	w.want("both say more again", w.next(), "laptop: limit dev", "laptop: room ops")
}

// EACH MESSAGE SAYS WHAT WAITS AND OPENS IT, and takes the place of the last
// one about it, on the device and at its push service.
func TestAMessageSaysWhatWaitsAndOpensIt(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.wait(ask("7", w.now))
	w.next()
	first := w.devices.told[0]
	if first.Title != "asks 7" || first.Body != "Which one?" || first.Navigate != external+"/dashboard#/inbox/ask/7" ||
		first.Timestamp != began.UnixMilli() || !first.Renotify || first.ttl != keptFor {
		t.Errorf("the message is %+v", first)
	}
	w.wait(ask("7", w.now.Add(time.Second)))
	w.next()
	if again := w.devices.told[0]; again.Tag != first.Tag || again.about != first.about || first.Tag != first.about ||
		!strings.HasPrefix(first.Tag, "asks:") {
		t.Errorf("the same question is about %q, then %q", first.Tag, again.Tag)
	}
}

// WHAT WAITED BEFORE THEY TURNED NOTIFICATIONS ON IS NOT NEWS, and what comes
// from then on is: turning a phone on would otherwise ring it with a backlog.
// Where nothing says when a thing came, what the first look finds was there.
//
// Mutation: take the first look's undated things for news; or forget, at the
// next holder's, that there was one.
func TestWhatWaitedBeforeNotificationsWereOnIsNotNews(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.turnOn("phone", grey, personpush.Groups()...)
	// ANOTHER NODE'S CLOCK dated the second, half a minute behind the store's.
	w.waits[grey].items = []personpush.Item{ask("old", w.now.Add(-25*time.Hour)),
		ask("new", w.now.Add(-24*time.Hour-30*time.Second)), limit("spent", 100)}
	w.want("the first look", w.next(), "phone: asks new")
	w.waits[grey].items = append(w.waits[grey].items, limit("since", 100))
	w.holder()
	w.want("the next holder's", w.next(), "phone: limit since")
	w.want("and no more", w.next())

	// A SECOND DEVICE makes nothing old: they had notifications on before it.
	w.turnOn("tablet", ada, personpush.Groups()...)
	w.devices.on[2].AddedAt = w.now
	w.wait(ask("7", w.now.Add(-time.Hour)))
	w.want("a device added since", w.next(), "laptop: asks 7", "tablet: asks 7")
}

// A FIRST LOOK THAT FOUND NOTHING IS REMEMBERED TOO: what comes before the next
// holder's is new to it.
//
// Mutation: write no record where nothing was told.
func TestAFirstLookThatFoundNothingIsRemembered(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.wait(limit("dev", 100))
	w.holder()
	w.want("the next holder's first look", w.next(), "laptop: limit dev")
}

// A PART THAT DID NOT ANSWER AT THE FIRST LOOK is found as it was: what it holds
// undated by its first whole answer was there already.
func TestAPartFirstReadLateHoldsNoNews(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.turnOn("phone", grey, personpush.Groups()...)
	w.waits[grey].failed = []personpush.Source{personpush.SourceBudgets}
	w.waits[grey].items = []personpush.Item{limit("spent", 100)}
	w.want("while it does not answer", w.next())
	w.waits[grey].failed = nil
	w.want("its first answer", w.next())
	w.waits[grey].items = append(w.waits[grey].items, limit("since", 100))
	w.want("what came after", w.next(), "phone: limit since")
}

// A PART THAT NEVER ANSWERS WHOLE HAS NEWS ALL THE SAME, from its second answer
// on.
//
// Mutation: wait for a whole answer before anything undated is news, and
// somebody a part of whose engine always holds more is told of no limit.
func TestAPartThatIsNeverWholeHasNews(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.turnOn("phone", grey, personpush.Groups()...)
	w.waits[grey].short = []personpush.Source{personpush.SourceBudgets}
	w.waits[grey].items = []personpush.Item{limit("spent", 100)}
	w.want("its first answer", w.next())
	w.waits[grey].items = append(w.waits[grey].items, limit("since", 100))
	w.want("its second", w.next(), "phone: limit since")
}

// WHAT THEY SAW ON A DASHBOARD IS NEVER TOLD, on whichever node they used it and
// however long ago they left; what came as they were leaving is.
//
// Mutation: ask only whether they are using one now, and everything they read
// today rings as they close the laptop.
func TestWhatTheySawIsNotTold(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	came := w.now
	w.wait(ask("seen", came), limit("seen", 100))
	w.used[ada] = came
	w.want("using it", w.next())
	w.now = came.Add(90 * time.Second)
	w.used[ada] = w.now
	w.wait(ask("missed", w.now))
	w.want("still using it", w.told())
	w.want("gone for half a minute", w.after(30*time.Second))
	w.want("gone for a minute", w.after(30*time.Second), "laptop: asks missed")
	w.want("and no more", w.next())
	w.holder()
	w.want("nor at the next holder's", w.next())
}

// A THING DATED AHEAD, by a node whose clock runs fast, is seen all the same by
// somebody at a dashboard since this node first had it.
//
// Mutation: believe its date.
func TestAThingDatedAheadIsSeenAllTheSame(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.wait(ask("7", w.now.Add(2*time.Minute)))
	w.used[ada] = w.now.Add(90 * time.Second)
	w.want("as it comes", w.next())
	w.now = w.used[ada]
	w.want("still using it", w.told())
	w.want("gone", w.after(2*time.Minute))
}

// DO NOT DISTURB HOLDS EVERYTHING BACK, and tells what still waits once it ends.
func TestDoNotDisturbTellsWhatWaitsOnceItEnds(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.waits[ada].quiet = w.now.Add(2 * time.Hour)
	w.wait(ask("settled", w.now), ask("waiting", w.now), limit("waiting", 100))
	w.want("quiet", w.next())
	w.want("an hour on", w.after(time.Hour))
	w.settle(ask("settled", w.now))
	w.want("once it ends", w.after(time.Hour), "laptop: asks waiting", "laptop: limit waiting")
}

// A ROW A NODE APPLIED LATE WAS ON NO SCREEN, whatever it says of when it was
// written: somebody who used the dashboard in between has not seen it.
//
// Mutation: believe the row, and a question that waited out a lagging node is
// never told to anybody.
func TestARowAppliedLateIsNotTakenForSeen(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	asked := w.now
	w.now = w.now.Add(10 * time.Minute)
	w.used[ada] = w.now.Add(-time.Minute)
	w.want("not here yet", w.told())
	w.wait(ask("late", asked))
	w.want("applied since", w.next(), "laptop: asks late")
}

// A NOTICE MARKED UNREAD AGAIN IS AS OLD AS IT EVER WAS: one from before they
// turned notifications on, and one from more than a week ago, are not news for
// having been away.
//
// Mutation: date it by the last look without it, and marking an old notice to
// come back to rings a phone.
func TestANoticeMarkedUnreadAgainIsAsOldAsEver(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	before, after := ask("before", w.now.Add(-25*time.Hour)), ask("after", w.now)
	w.want("neither waits", w.next())
	w.wait(before)
	w.want("from before notifications were on", w.next())
	w.now = after.At.Add(tellWithin)
	w.want("neither waits", w.next())
	w.wait(after)
	w.want("from more than a week ago", w.next())
}

// WHAT IS SETTLED IS FORGOTTEN: a limit spent again tomorrow is news again. A
// condition that comes and goes within minutes is one, and a notice somebody
// marks unread again is told once however long it was away.
func TestWhatComesBackIsNewsOnlyWhereItSettled(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	spent, asked := limit("dev", 100), ask("7", w.now)
	w.wait(spent, asked)
	w.want("both new", w.next(), "laptop: asks 7", "laptop: limit dev")
	w.settle(spent)
	w.settle(asked)
	w.want("settled", w.next())
	w.wait(spent)
	w.want("back within minutes", w.after(5*time.Minute))
	w.settle(spent)
	w.want("settled again", w.next())
	w.want("still away", w.after(5*time.Minute))
	w.wait(spent)
	w.want("and back within minutes of that", w.next())
	w.settle(spent)
	w.want("settled once more", w.next())
	w.want("for good", w.after(settledAfter))
	w.wait(spent, asked)
	w.want("back an hour later", w.after(time.Hour), "laptop: limit dev")
	w.settle(asked)
	w.want("the question answered", w.next())
	for range 9 {
		w.want("for days", w.after(24*time.Hour))
	}
	if told, _ := w.record(); len(told.Dated) != 0 || len(told.Marked) != 1 {
		t.Errorf("what is told of a question answered long ago is kept: %+v", told)
	}
	w.wait(asked)
	w.want("marked unread after that", w.next())
}

// A PART THAT DID NOT ANSWER SETTLES NOTHING, nor does one that holds more than
// it answered: what is missing may wait still, and would ring again.
func TestAPartThatDidNotAnswerSettlesNothing(t *testing.T) {
	t.Parallel()
	for name, lose := range map[string]func(*waiting){
		"not answering": func(of *waiting) { of.failed = []personpush.Source{personpush.SourceBudgets} },
		"with the rest": func(of *waiting) { of.err = errors.New("no estate") },
		"holding more": func(of *waiting) {
			of.short, of.items = []personpush.Source{personpush.SourceBudgets}, nil
		},
	} {
		w := newWorld(t)
		w.wait(limit("dev", 100))
		w.want(name+": new", w.next(), "laptop: limit dev")
		of := w.waits[ada]
		lose(of)
		w.want(name+": away", w.next())
		w.want(name+": for an hour", w.after(time.Hour))
		of.failed, of.short, of.items, of.err = nil, nil, nil, nil
		w.wait(limit("dev", 100))
		w.want(name+": back", w.next())
	}
}

// A DEVICE THAT COULD NOT BE REACHED IS OWED WHAT THE OTHERS WERE TOLD, until it
// takes it, or its person has seen the thing or dealt with it.
//
// Mutation: call a thing told once it is told anywhere, and a phone whose push
// service was down for a minute never hears of it.
func TestADeviceThatCouldNotBeReachedIsToldLater(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.turnOn("phone", ada, personpush.Groups()...)
	w.devices.answers["phone"] = webpush.Retry
	w.wait(ask("kept", w.now), ask("settled", w.now))
	w.want("the phone is away", w.next(), "laptop: asks kept", "laptop: asks settled")
	w.settle(ask("settled", w.now))
	w.want("still", w.next())
	delete(w.devices.answers, "phone")
	w.want("back", w.next(), "phone: asks kept")
	w.want("and no more", w.next())

	// WHAT IT IS OWED IS NOT TOLD ON AN EARLIER ANSWER: the question may have
	// been dealt with since.
	w.devices.answers["phone"] = webpush.Retry
	w.wait(ask("unread", w.now))
	w.want("away again", w.next(), "laptop: asks unread")
	delete(w.devices.answers, "phone")
	w.waits[ada].failed = []personpush.Source{personpush.SourceAsks}
	w.want("while nobody can say it waits", w.next())
	w.waits[ada].failed = nil
	w.want("once somebody can", w.next(), "phone: asks unread")

	w.devices.answers["phone"] = webpush.Retry
	w.wait(ask("seen", w.now))
	w.want("away again", w.next(), "laptop: asks seen")
	delete(w.devices.answers, "phone")
	w.used[ada] = w.now.Add(time.Minute)
	w.want("seen on a dashboard since", w.after(3*time.Minute))
}

// WHAT NO DEVICE COULD BE HANDED IS NEWS STILL, to whoever holds the lease next;
// what one refused is not, or it would be refused at every look.
func TestWhatNobodyTookIsStillNews(t *testing.T) {
	t.Parallel()
	for answer, want := range map[webpush.Outcome][]string{
		webpush.Retry:   {"laptop: asks 7"},
		webpush.Gone:    {"laptop: asks 7"},
		webpush.Refused: nil,
	} {
		w := newWorld(t)
		w.devices.answers["laptop"] = answer
		w.wait(ask("7", w.now))
		w.want(string(answer), w.next())
		delete(w.devices.answers, "laptop")
		w.holder()
		w.want(string(answer)+", then the next holder", w.next(), want...)
	}
}

// THE NEXT HOLDER TELLS NOTHING TWICE and nothing late: what came while nobody
// held the lease is news to it.
func TestTheNextHolderTellsWhatIsNewSince(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.wait(ask("told", w.now), limit("told", 100))
	w.want("the first holder", w.next(), "laptop: asks told", "laptop: limit told")
	w.wait(ask("since", w.now.Add(time.Hour)), limit("since", 100))
	w.holder()
	w.want("the next one", w.after(2*time.Hour), "laptop: asks since", "laptop: limit since")
	w.settle(limit("told", 100))
	w.holder()
	w.want("settled while nobody looked", w.next())
	w.want("for good", w.after(settledAfter))
	w.wait(limit("told", 100))
	w.want("and spent again", w.next(), "laptop: limit told")
}

// A WEEK AFTER IT CAME NOTHING IS NEWS: a company whose engine was off for a
// month does not ring everybody with last month.
func TestAThingOlderThanAWeekIsNotNews(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.devices.on[0].AddedAt = w.now.Add(-60 * 24 * time.Hour)
	w.holder()
	w.wait(ask("old", w.now.Add(-tellWithin)), ask("lately", w.now.Add(-tellWithin).Add(time.Hour)))
	w.want("after an outage", w.next(), "laptop: asks lately")
}

// A GROUP NO DEVICE TAKES IS NOT TOLD, then or once it is switched on: that tells
// what comes from then on.
func TestASwitchTurnedOnTellsWhatComesFromThenOn(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.devices.on[0].Groups = []personpush.Group{personpush.GroupNeedsYou}
	w.wait(room("ops", w.now), ask("7", w.now))
	w.want("messages off", w.next(), "laptop: asks 7")
	w.devices.on[0].Groups = personpush.Groups()
	w.want("switched on", w.next())
	w.wait(room("ops", w.now))
	w.want("the next message", w.next(), "laptop: room ops")
}

// MORE THAN THREE OF A GROUP ARE ONE MESSAGE that names the newest and opens
// where they all are.
func TestManyThingsAreToldTogether(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	for i := range 5 {
		w.wait(ask(fmt.Sprint(i), w.now.Add(time.Duration(i)*time.Second)))
	}
	for i := range 4 {
		w.wait(room(fmt.Sprint(i), w.now))
	}
	w.want("all at once", w.after(time.Minute), "laptop: 5 things need you", "laptop: New messages in 4 places")
	for _, m := range w.devices.told {
		switch m.Title {
		case "5 things need you":
			if m.Body != "asks 4\nasks 3\nasks 2\nand 2 more" || m.Navigate != external+"/dashboard#/inbox" {
				t.Errorf("the questions are told as %+v", m)
			}
		default:
			if !strings.HasSuffix(m.Body, "\nand 1 more") || m.Navigate != external+"/dashboard#/chatlet" {
				t.Errorf("the rooms are told as %+v", m)
			}
		}
	}
	w.want("and no more", w.next())
	for i := range 3 {
		w.wait(ask(fmt.Sprint("few", i), w.now))
	}
	w.want("three", w.next(), "laptop: asks few0", "laptop: asks few1", "laptop: asks few2")

	// A MENTION AMONG THE ROOMS is in the Inbox, where the chat's are not.
	mention := room("mention", w.now)
	mention.Source = personpush.SourceWork
	w.wait(mention, room("a", w.now), room("b", w.now), room("c", w.now))
	w.want("rooms and a mention", w.next(), "laptop: New messages in 4 places")
	if m := w.devices.told[0]; m.Navigate != external+"/dashboard#/inbox" {
		t.Errorf("a mention among rooms opens %q", m.Navigate)
	}
}

// A BUSY ROOM RINGS FIVE TIMES IN TEN MINUTES, and what comes past that is told
// once there is room for it. Another group's messages are not held back by it.
func TestABusyRoomDoesNotRingOnAndOn(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	for range burst {
		w.wait(room("ops", w.now))
		w.want("a message", w.next(), "laptop: room ops")
	}
	for range 5 {
		w.wait(room("ops", w.now), room("other", w.now))
		w.want("one more", w.next())
	}
	w.wait(ask("7", w.now))
	w.want("something else", w.next(), "laptop: asks 7")
	w.want("ten minutes after the first", w.after(burstWithin-10*Tick), "laptop: New messages in 2 places")
}

// A CALL HELD FOR ITS DELEGATES IS DATED ONCE IT IS ESCALATED, and undated while
// it only lapsed: the one question either way, told once.
func TestAThingThatComesToBeDatedIsTheSameOne(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	undated := ask("7", time.Time{})
	w.wait(undated)
	w.want("lapsed", w.next(), "laptop: asks 7")
	w.wait(ask("7", w.now.Add(time.Second)))
	w.want("escalated", w.next())
	w.wait(undated)
	w.want("and back", w.next())
	w.wait(ask("7", w.now))
	w.want("asked again since", w.next())
}

// A RECORD NEVER OUTGROWS ITS BOUND, and past it tells nothing twice: the oldest
// go, with everything as old as they are.
//
// Mutation: drop them without saying up to when, and each rings again.
func TestARecordPastItsBoundTellsNothingTwice(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	for i := range coord.MaxPushToldDated + 40 {
		w.wait(ask(fmt.Sprint(i), w.now.Add(time.Duration(i)*time.Millisecond)))
	}
	w.want("all at once", w.next(), fmt.Sprintf("laptop: %d things need you", coord.MaxPushToldDated+40))
	w.holder()
	w.want("the next holder", w.next())
	told, _ := w.record()
	if n := count(told.Dated); n != coord.MaxPushToldDated || told.Before.IsZero() {
		t.Errorf("the record holds %d, everything told before %v", n, told.Before)
	}
	for i := range coord.MaxPushToldMarked + 1 {
		w.wait(limit(fmt.Sprint(i), 1))
	}
	w.want("more conditions than it holds", w.next(),
		fmt.Sprintf("laptop: %d things need you", coord.MaxPushToldMarked+1))
	w.want("which it does not say again", w.next())
	if told, _ = w.record(); count(told.Marked) != coord.MaxPushToldMarked {
		t.Errorf("the record holds %d conditions, want the %d it may", count(told.Marked), coord.MaxPushToldMarked)
	}
}

// A DEVICE IS TOLD BEFORE ITS MESSAGES END, once, on itself alone: whoever reads
// them off a locked phone never opens the dashboard there.
func TestADeviceIsWarnedBeforeItsMessagesEnd(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.turnOn("phone", ada, personpush.GroupFinished)
	w.devices.on[1].SeenAt = w.now.Add(-warnUnseen)
	w.used[ada] = w.now
	w.want("using a dashboard elsewhere", w.next())
	w.want("away", w.after(time.Minute), "phone: Notifications here are about to end")
	if m := w.devices.told[0]; m.Body != "This browser hasn't opened Crewlet for 83 days, and after 90 they stop. "+
		"Open it to keep them on." {
		t.Errorf("it says %q", m.Body)
	}
	w.holder()
	w.want("and no more", w.after(24*time.Hour))
	w.devices.on[1].SeenAt = w.now
	w.want("opened", w.next())
	w.now = w.now.Add(warnUnseen)
	w.devices.on[0].SeenAt = w.now
	w.waits[ada].quiet = w.now.Add(3 * day)
	w.want("and away again, not to be disturbed", w.told())
	w.want("until three days on", w.after(3*day), "phone: Notifications here are about to end")
	if m := w.devices.told[0]; !strings.Contains(m.Body, "for 86 days, and after 90") {
		t.Errorf("told late it says %q", m.Body)
	}
}

// THE COSTLY PARTS ARE READ LESS OFTEN, and what a look left out is neither
// settled nor told on what an earlier one read.
func TestTheCostlyPartsAreReadLessOften(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	alarm := personpush.Item{Source: personpush.SourcePlatform, ID: "disk", Group: personpush.GroupNeedsYou,
		Title: "a full disk", Open: "#/inbox/condition/disk"}
	w.wait(alarm)
	w.want("left out", w.next())
	if read := w.waits[ada].read; len(read) != len(personpush.Sources())-len(slower) {
		t.Errorf("a look twenty seconds after the first reads %v", read)
	}
	w.want("a minute after the first", w.after(2*Tick), "laptop: a full disk")
	w.settle(alarm)
	for range 40 {
		w.want("settled", w.next())
	}
	if _, marked := w.record(); !marked || w.waits[ada].read == nil {
		t.Fatal("no record, or nothing read")
	}
	if told, _ := w.record(); len(told.Marked) != 0 {
		t.Errorf("a condition gone for a quarter of an hour is still held: %+v", told)
	}
}

// NOBODY IS TOLD WHO CANNOT BE JUDGED: somebody suspended, one this node cannot
// place, and anybody while it cannot say who is using a dashboard. What waits
// then is news once it can.
func TestNobodyIsToldWhoCannotBeJudged(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ set, clear func(*world) }{
		"may not act": {func(w *world) { w.who[ada] = iam.Anonymous }, func(w *world) { clear(w.who) }},
		"unplaced":    {func(w *world) { w.who[ada] = iam.Unknown }, func(w *world) { clear(w.who) }},
		"unheard":     {func(w *world) { w.unheard = true }, func(w *world) { w.unheard = false }},
		"unread": {func(w *world) { w.waits[ada].err = errors.New("no estate") },
			func(w *world) { w.waits[ada].err = nil }},
		"perhaps not to be disturbed": {func(w *world) { w.waits[ada].quietErr = errors.New("no store") },
			func(w *world) { w.waits[ada].quietErr = nil }},
	} {
		w := newWorld(t)
		w.turnOn("phone", grey, personpush.Groups()...)
		w.next()
		w.wait(ask("7", w.now), limit("dev", 100))
		w.waits[grey].items = []personpush.Item{ask("8", w.now)}
		c.set(w)
		want := []string{"phone: asks 8"}
		if name == "unheard" {
			want = nil
		}
		w.want(name, w.next(), want...)
		c.clear(w)
		got := w.next()
		w.want(name+", then not", slices.DeleteFunc(got, func(s string) bool { return s == "phone: asks 8" }),
			"laptop: asks 7", "laptop: limit dev")
	}
}

// ONE NODE TELLS PEOPLE AT A TIME, and only what the records leave untold: one
// that has lost the lease tells nothing more, and one that has it again reads
// the records anew.
//
// Mutation: go on through the pass once the claim is gone, and two nodes ring
// everybody; keep what it knew, and what the other told is told again.
func TestOneNodeTellsPeopleAtATime(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.turnOn("phone", grey, personpush.Groups()...)
	w.next()
	held, claims := true, 0
	lose := func() {}
	w.options.Claim = func(context.Context) (bool, error) {
		claims++
		lose()
		return held, nil
	}
	w.holder()
	w.want("held", w.next())

	// THE LEASE GOES BETWEEN TWO PEOPLE, a step of whom took a while.
	w.wait(ask("7", w.now))
	w.waits[grey].items = []personpush.Item{ask("8", w.now)}
	w.now = w.now.Add(Tick)
	w.devices.told = nil
	claims, lose = 0, func() { held = claims < 2 }
	slow := &slowWaits{world: w}
	w.duty.o.Waits = slow
	if err := w.duty.Step(t.Context()); !errors.Is(err, errLost) || len(w.devices.told) != 1 {
		t.Fatalf("a claim lost between two people: %v, told %+v", err, w.devices.told)
	}

	// THE PEER tells the other, and gives the lease up.
	mine := w.duty
	mine.o.Waits = w
	w.options.Claim = always
	w.holder()
	peer := w.duty
	w.want("the peer", w.next(), "phone: asks 8")
	w.duty, held, lose = mine, true, func() {}
	w.want("back here", w.after(time.Hour))

	// AND ONCE MORE BETWEEN TWO PASSES.
	held = false
	w.wait(ask("9", w.now))
	w.want("while a peer has it", w.after(time.Minute))
	w.duty = peer
	w.want("the peer again", w.told(), "laptop: asks 9")
	w.duty, held = mine, true
	w.want("back here again", w.next())
}

// A RECORD SOMEBODY ELSE HAS WRITTEN ENDS THE PASS, whatever the lease says: a
// node that slept past its claim knows less than the one that wrote it.
//
// Mutation: write over it, and what the other told is told again.
func TestARecordWrittenElsewhereEndsThePass(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	mine := w.duty
	w.holder()
	w.wait(ask("theirs", w.now))
	w.want("another holder", w.next(), "laptop: asks theirs")
	w.settle(ask("theirs", w.now))
	w.duty = mine
	w.wait(ask("mine", w.now))
	w.now, w.devices.told = w.now.Add(Tick), nil
	if err := w.duty.Step(t.Context()); !errors.Is(err, errLost) {
		t.Fatalf("the record was written elsewhere, and the pass answered %v", err)
	}
	w.wait(ask("theirs", began))
	w.want("on what the store has", w.next(), "laptop: asks mine")
}

// slowWaits is reads that take a tick each.
type slowWaits struct{ *world }

func (s *slowWaits) PersonWaits(ctx context.Context, without ...personpush.Source) (personpush.Waits, error) {
	s.now = s.now.Add(Tick)
	return s.world.PersonWaits(ctx, without...)
}

// A CLAIM NOBODY ANSWERED LEAVES THE LEASE THIS NODE'S for as long as a person's
// step still ends within it.
func TestAnUnansweredClaimHoldsForTheRestOfItsLease(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	var down error
	w.options.Claim = func(context.Context) (bool, error) { return down == nil, down }
	w.holder()
	w.want("held", w.next())
	down = errors.New("the store does not answer")
	w.wait(ask("7", w.now))
	for _, c := range []struct {
		after time.Duration
		told  int
	}{{Tick, 1}, {Tick, 1}} {
		w.now = w.now.Add(c.after)
		if err := w.duty.Step(t.Context()); !errors.Is(err, down) || len(w.devices.told) != c.told {
			t.Errorf("%s on: %v, told %d", c.after, err, len(w.devices.told))
		}
		w.wait(ask("8", w.now))
	}
	if w.duty.people != nil {
		t.Error("a lease that may have run out left this node its memory")
	}

	// NOR DOES ONE THAT WAS A PEER'S AT THE LAST ANSWER, a moment ago.
	down = nil
	w.want("held again", w.next(), "laptop: asks 8")
	peers := true
	w.duty.o.Claim = func(context.Context) (bool, error) { return !peers && down == nil, down }
	w.want("a peer's", w.next())
	down = errors.New("the store does not answer")
	w.wait(ask("9", w.now))
	w.devices.told = nil
	if err := w.duty.Step(t.Context()); !errors.Is(err, down) || len(w.devices.told) != 0 {
		t.Errorf("a peer's lease, and then no answer: %v, told %+v", err, w.devices.told)
	}
}

// A WRITE THAT FAILS TELLS NOTHING TWICE: the holder knows what it told, and
// writes it once the store answers.
func TestAWriteThatFailsIsMadeAgain(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.records.down = errors.New("the store does not answer")
	w.wait(ask("7", w.now))
	w.want("unwritten", w.next(), "laptop: asks 7")
	w.want("and not told again", w.next())
	w.records.down = nil
	w.want("nor as it is written", w.next())
	w.holder()
	w.want("nor by the next holder", w.next())
}

// RECORDS NOBODY CAN READ TELL NOBODY: taken for none, everybody is told
// everything again.
func TestRecordsNobodyCanReadTellNobody(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.wait(ask("told", w.now))
	w.want("new", w.next(), "laptop: asks told")
	w.holder()
	w.records.unread = errors.New("the store does not answer")
	w.wait(ask("since", w.now))
	w.now, w.devices.told = w.now.Add(Tick), nil
	if err := w.duty.Step(t.Context()); !errors.Is(err, w.records.unread) || len(w.devices.told) != 0 {
		t.Errorf("records nobody can read: %v, told %+v", err, w.devices.told)
	}
	w.records.unread = nil
	w.want("read again", w.next(), "laptop: asks since")
}

// THE RECORD ENDS WITH THE LAST DEVICE, and what is news begins again with the
// next one.
func TestTheRecordEndsWithTheLastDevice(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.wait(limit("dev", 100))
	w.want("new", w.next(), "laptop: limit dev")
	w.devices.on = nil
	w.want("turned off", w.next())
	if _, found := w.record(); found {
		t.Error("the record of somebody with no device is kept")
	}
	w.wait(limit("since", 100))
	w.turnOn("phone", ada, personpush.Groups()...)
	w.devices.on[0].AddedAt = w.now
	w.want("turned on again", w.next())
	w.wait(limit("new", 100))
	w.want("what comes since", w.next(), "phone: limit new")
}

// A THING THAT CANNOT BE SAID IS TRIED ONCE, and keeps nothing else from being
// told.
func TestAThingThatCannotBeSaidIsTriedOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	unsaid := ask("7", w.now)
	unsaid.Title = ""
	w.wait(unsaid, ask("8", w.now))
	w.want("the other is told", w.next(), "laptop: asks 8")
	if told, _ := w.record(); count(told.Dated) != 2 {
		t.Errorf("the record holds %+v; want both", told)
	}
}

// A PASS THAT TAKES LONG IS FOLLOWED BY A LONGER REST, so a company of many
// people never takes the node over.
func TestALongPassIsFollowedByALongerRest(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.duty.o.Waits = &slowWaits{world: w}
	w.next()
	w.duty.o.Waits = w
	w.wait(ask("7", w.now))
	for range restsFor - 1 {
		w.want("resting", w.next())
	}
	w.want("rested", w.next(), "laptop: asks 7")
}

func TestADutyNeedsWhatItTellsPeopleBy(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	for name, without := range map[string]func(*Options){
		"devices": func(o *Options) { o.Devices = nil }, "waits": func(o *Options) { o.Waits = nil },
		"people": func(o *Options) { o.People = nil }, "as": func(o *Options) { o.As = nil },
		"records": func(o *Options) { o.Records = nil }, "claim": func(o *Options) { o.Claim = nil },
		"external": func(o *Options) { o.External = "" },
	} {
		o := w.options
		without(&o)
		if _, err := New(o); err == nil {
			t.Errorf("a duty without its %s was built", name)
		}
	}
}
