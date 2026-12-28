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
// Mutations: vouch for one while another wasn't held against this one's; while this one's is short, is written no more, or came out of a
// crash and isn't proven; for one that lacks messages; or by a member that has none itself.
func TestACopyIsVouchedForOnceItWasHeldAgainstEveryOther(t *testing.T) {
	t.Parallel()
	all := func(member string) streamCopy { return held(member, 266, 1, 266) }
	lost := func(member string) streamCopy { return held(member, 197, 70, 266) }
	type said struct {
		mine, other streamCopy
		after       time.Duration
	}
	alike := []said{{all("a"), all("b"), 0}, {all("a"), all("c"), 0}}
	for name, tc := range map[string]struct {
		crashed string // whose server started after a crash
		says    []said
		want    string
	}{
		"all of them alike":                      {says: alike, want: "a b c"},
		"one that never answered":                {says: alike[:1]},
		"one that lost messages":                 {says: []said{alike[0], {all("a"), lost("c"), 0}}, want: "a b"},
		"this one lost messages":                 {says: []said{alike[0], {lost("a"), all("c"), 0}}},
		"this one is written no more":            {says: append(slices.Clone(alike), said{stopped(all("a")), all("b"), time.Second})},
		"another is written no more":             {says: append(slices.Clone(alike), said{all("a"), stopped(all("c")), time.Second}), want: "a b"},
		"another never was":                      {says: []said{alike[0], {all("a"), stopped(all("c")), 0}}},
		"this one's server crashed":              {crashed: "a", says: alike},
		"it crashed, and looked twice":           {crashed: "a", says: append(slices.Clone(alike), said{all("a"), all("b"), staysFor}, said{all("a"), all("c"), staysFor}), want: "a b c"},
		"another's server crashed":               {crashed: "c", says: alike, want: "a b"},
		"it crashed, and was looked at twice":    {crashed: "c", says: append(slices.Clone(alike), said{all("a"), all("c"), staysFor}), want: "a b c"},
		"one that has no copy itself":            {says: []said{{streamCopy{}, all("b"), 0}, {streamCopy{}, all("c"), 0}}},
		"behind by what is on its way to it yet": {says: []said{alike[0], {all("a"), held("c", 260, 1, 260), 0}}, want: "a b"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := recordOf("a")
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
			var got []string
			for _, member := range []string{"a", "b", "c"} {
				of := r.said[idOf(member)].copies
				if member == "a" {
					of = r.own
				}
				if r.memberOf(idOf(member), member, store{}, of).Copies["S"].Whole {
					got = append(got, member)
				}
			}
			if whole := strings.Join(got, " "); whole != tc.want {
				t.Errorf("it vouches for the copies of %q, want %q", whole, tc.want)
			}
		})
	}
}
