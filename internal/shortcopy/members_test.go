package shortcopy

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
)

// sizedServer is member a's server, which says what it stores beside its copy.
type sizedServer struct {
	ownCopy
	has store
}

func (s sizedServer) Jsz(opts *server.JSzOptions) (*server.JSInfo, error) {
	info, err := s.ownCopy.Jsz(opts)
	info.Config.MaxStore, info.Store, info.ReservedStore = s.has.limit, uint64(s.has.stored), uint64(s.has.reserved)
	return info, err
}

// EACH MEMBER TELLS WHAT IT STORES ITSELF, this one's read here and the others' as they answer: what it may, does and has promised to, and of
// each copy how far it has come, how long its server keeps what it holds, the most that it lets it take, whether it is still written, and
// whether it is known to be whole.
// One whose streams are off says no more than that, and one that gives no answer now is left out, whatever it said an hour ago.
//
// Mutations: tell what a member said before; leave out one whose streams are off, this member among them; tell what it stores by another's
// answer; tell of the others where the asker has gone; vouch for no copy; leave out how long one is kept, or how much it may take; say
// of one without a limit what the broker does, -1.
func TestEachMemberTellsWhatItStores(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		sized := func(member string, bytes uint64, ceiling int64, keepsFor time.Duration, has store) (sizedServer, *streamCopy) {
			c := with(held(member, 266, 1, 266), func(c *streamCopy) { c.bytes, c.ceiling, c.keepsFor = bytes, ceiling, keepsFor })
			return sizedServer{ownCopy{&c}, has}, &c
		}
		own, mine := sized("a", 30, 35, 24*time.Hour, store{limit: 100, stored: 40, reserved: 35})
		w := &Watch{ns: own, stopped: writesAll, storeDir: t.TempDir(), wake: make(chan struct{}, 1), record: newRecord("a")}
		w.record.said[idOf("d")] = report{at: time.Now().Add(-time.Hour), copies: copies(held("d", 9, 1, 9), false)}
		w.record.stores[idOf("d")] = store{limit: 9}
		b, _ := sized("b", 20, -1, 48*time.Hour, store{limit: -1, stored: 70})
		go func() {
			for {
				select {
				case <-t.Context().Done():
					return
				case <-w.wake:
				}
				w.mu.Lock()
				w.record.healths[idOf("b")] = health{server: "B1", told: true, stopped: map[string]bool{"S": true}}
				w.mu.Unlock()
				for member, says := range map[string]sizedServer{"b": b, "c": {ownCopy{switchedOff}, store{}}} {
					info, err := says.Jsz(nil)
					info.ID = map[string]string{"b": "B1", "c": "C1"}[member]
					body, unwritten := json.Marshal(server.ServerAPIJszResponse{Server: &server.ServerInfo{Name: member, ID: info.ID}, Data: info})
					if err != nil || unwritten != nil {
						t.Errorf("%s says nothing: %v, %v", member, err, unwritten)
					}
					w.answered(&nats.Msg{Data: body})
				}
			}
		}()
		others := []Member{
			{Node: "b", Limit: -1, Stored: 70, Copies: map[string]Copy{"S": {Last: 266, Bytes: 20, MaxAge: 48 * time.Hour, Stopped: true}}},
			{Node: "c", Off: true},
		}
		want := append([]Member{{Node: "a", Limit: 100, Stored: 40, Reserved: 35, Copies: map[string]Copy{"S": {Last: 266, Bytes: 30, MaxAge: 24 * time.Hour, MaxBytes: 35}}}}, others...)
		if got, err := w.Members(t.Context()); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("the members store %+v (%v), want %+v", got, err, want)
		}
		mine.last, mine.msgs = 270, 270
		w.mu.Lock()
		w.record.judged[pair{"S", idOf("b")}], w.record.judged[pair{"S", idOf("c")}] = true, true // While both wrote theirs.
		w.mu.Unlock()
		want[0].Copies["S"] = Copy{Last: 270, Bytes: 30, MaxAge: 24 * time.Hour, MaxBytes: 35, Whole: true}
		if got, err := w.Members(t.Context()); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("asked again they store %+v (%v), want %+v", got, err, want)
		}
		w.ns = sizedServer{ownCopy{switchedOff}, store{}}
		if got, err := w.Members(t.Context()); err != nil || !reflect.DeepEqual(got, append([]Member{{Node: "a", Off: true}}, others...)) {
			t.Errorf("with its own streams off a member hears %+v (%v), want %+v beside it", got, err, others)
		}
		gone, leave := context.WithCancel(t.Context())
		leave()
		if got, err := w.Members(gone); err == nil || got != nil {
			t.Errorf("nobody waits any more, and is told %+v (%v)", got, err)
		}
	})
	if got, err := (*Watch)(nil).Members(t.Context()); got != nil || err != nil {
		t.Errorf("a server that has no cluster tells of %+v (%v)", got, err)
	}
}

// A COPY IS VOUCHED FOR BY A MEMBER THAT HELD ITS OWN AGAINST EACH OTHER and found it short of none, since whoever gives one of them up
// goes by it. A copy that it never saw may hold what all the others lack. One that it did see holds no more than it did then, whether its
// server is away now or writes it no more.
//
// ONE THAT IT FOUND SHORT IT SAYS SO OF, unless its own copy is no better. AND OF A MAILBOX IT KNOWS NOTHING RIGHT AFTER ITS START, not
// even of its own copy, which may have been cut down to a short leader's: only once that met every other one.
//
// Mutations: say nothing of a short one, or call one short though this one is; vouch for its own mailbox at the first look after its start;
// vouch for one while another wasn't held against this one's; while this one's is short, is written no more, or came out of a
// crash and isn't proven; for one that lacks messages; by a member that has none itself; or while its server names nobody else.
func TestACopyIsVouchedForOnceItWasHeldAgainstEveryOther(t *testing.T) {
	t.Parallel()
	all := func(member string) streamCopy { return held(member, 266, 1, 266) }
	lost := func(member string) streamCopy { return held(member, 197, 70, 266) }
	type said struct {
		mine, other streamCopy
		after       time.Duration
	}
	alone := func(copies int) streamCopy {
		return with(all("a"), func(c *streamCopy) { c.members, c.copies = ids("a"), copies })
	}
	alike := []said{{all("a"), all("b"), 0}, {all("a"), all("c"), 0}}
	letters := []said{{mail("a", 990), mail("b", 990), 0}, {mail("a", 990), mail("c", 990), 0}}
	for name, tc := range map[string]struct {
		crashed string // whose server started after a crash
		started bool   // this one's only just did, after a clean stop
		fresh   bool   // It started, and nobody is in doubt.
		says    []said
		want    string
		short   string
	}{
		"all of them alike":                      {says: alike, want: "a b c"},
		"one that never answered":                {says: alike[:1]},
		"one that lost messages":                 {says: []said{alike[0], {all("a"), lost("c"), 0}}, want: "a b", short: "c"},
		"this one lost messages":                 {says: []said{alike[0], {lost("a"), all("c"), 0}}, short: "a"},
		"this one is written no more":            {says: append(slices.Clone(alike), said{stopped(all("a")), all("b"), time.Second})},
		"another is written no more":             {says: append(slices.Clone(alike), said{all("a"), stopped(all("c")), time.Second}), want: "a b"},
		"another never was":                      {says: []said{alike[0], {all("a"), stopped(all("c")), 0}}},
		"this one's server crashed":              {crashed: "a", says: alike},
		"it crashed, and looked twice":           {crashed: "a", says: append(slices.Clone(alike), said{all("a"), all("b"), staysFor}, said{all("a"), all("c"), staysFor}), want: "a b c"},
		"another's server crashed":               {crashed: "c", says: alike, want: "a b"},
		"it crashed, and was looked at twice":    {crashed: "c", says: append(slices.Clone(alike), said{all("a"), all("c"), staysFor}), want: "a b c"},
		"a mailbox, just started":                {says: letters, fresh: true, want: "a b c"},
		"a mailbox, just started beside a doubt": {started: true, says: letters},
		"a mailbox, met twice since the start":   {started: true, says: append(slices.Clone(letters), said{mail("a", 990), mail("b", 990), staysFor}, said{mail("a", 990), mail("c", 990), staysFor}), want: "a b c"},
		"a mailbox, met by one alone":            {started: true, says: append(slices.Clone(letters), said{mail("a", 990), mail("b", 990), staysFor})},
		"its server names nobody else of three":  {says: []said{{alone(3), all("b"), 0}, {alone(3), all("c"), 0}}},
		"the only copy there is":                 {says: []said{{alone(1), streamCopy{member: idOf("b")}, 0}}, want: "a"},
		"one that has no copy itself":            {says: []said{{streamCopy{}, all("b"), 0}, {streamCopy{}, all("c"), 0}}},
		"behind by what is on its way to it yet": {says: []said{alike[0], {all("a"), held("c", 260, 1, 260), 0}}, want: "a b"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := recordOf("a")
			if tc.fresh {
				r = startedRecord("a")
			}
			if tc.started {
				r = besideDoubt("a")
			}
			if tc.crashed != "" {
				r.runs[idOf(tc.crashed)] = run{crashed: true, began: noon}
			}
			for _, s := range tc.says {
				own, now := map[string]streamCopy{}, noon.Add(s.after)
				if s.mine.group != "" {
					own = copies(s.mine, false)
				}
				r.before = own
				r.hears(s.other.member, "since", copies(s.other, false), now)
				r.look(own, copies(s.other, false), now)
			}
			var got, short []string
			for _, member := range []string{"a", "b", "c"} {
				of := r.said[idOf(member)].copies
				if member == "a" {
					of = r.own
				}
				is := r.memberOf(idOf(member), member, store{}, of).Copies["S"]
				if is.Whole {
					got = append(got, member)
				}
				if is.Short {
					short = append(short, member)
				}
			}
			if finds := strings.Join(short, " "); finds != tc.short {
				t.Errorf("it calls the copies of %q short, want %q", finds, tc.short)
			}
			if whole := strings.Join(got, " "); whole != tc.want {
				t.Errorf("it vouches for the copies of %q, want %q", whole, tc.want)
			}
		})
	}
}
