package engine

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/shortcopy"
)

// fleetServers is the servers of a fleet that a case has nothing more to say of.
var fleetServers = []string{"node-a", "node-b", "node-c"}

// peersOf is the raft peer ids of servers.
func peersOf(servers ...string) (ids []string) {
	for _, server := range servers {
		ids = append(ids, raftpeer.IDOf(server))
	}
	return ids
}

// A SERVER KEEPS A TENTH OF WHAT IT MAY STORE FREE when it is given a copy, whichever of them the broker gives it to: one that is full
// writes nothing any more, whatever else it holds. A ceiling that a server hasn't got is no more than the broker passing it over, unless too few
// are left; and one that doesn't run is taken last, once enough others hold the stream.
//
// Mutations: go by the servers that have the stream already; let one through that hasn't said; go by the ceilings that a server has promised in
// place of what it holds, or by what it holds in place of both where the stream has a ceiling; leave a server that is passed over
// among those that may be given one; hold a server to a limit that it hasn't; give one a copy that it refuses, or two of them.
func TestAServerKeepsATenthOfWhatItMayStoreFree(t *testing.T) {
	t.Parallel()
	const (
		more = ": give it a larger volume, or more `stream.store_max_bytes` where that is set, and restart it"
		full = "node-b may store 10.0 GiB, and one more copy would leave less than a tenth of that free" + more
	)
	stream := func(bytes, most int64) jetstream.FleetStream {
		return jetstream.FleetStream{Name: "A", Copies: 1, Sure: 1, Bytes: uint64(bytes << 30), MaxBytes: uint64(most << 30), On: peersOf("node-a")}
	}
	holds := func(node string, limit, stored, reserved int64) shortcopy.Member {
		if limit > 0 {
			limit <<= 30
		}
		return shortcopy.Member{Node: node, Limit: limit, Stored: stored << 30, Reserved: reserved << 30}
	}
	free := holds("node-c", -1, 500, 500)
	for name, tc := range map[string]struct {
		stream  jetstream.FleetStream
		copies  int
		stores  []shortcopy.Member
		offline []string
		want    string
	}{
		"room for it":                         {stream: stream(3, 0), copies: 3, stores: []shortcopy.Member{holds("node-b", 10, 5, 9), free}},
		"as many copies as it has":            {stream: stream(5, 0), copies: 1, stores: []shortcopy.Member{holds("node-b", 10, 5, 5), free}},
		"a copy that leaves less":             {stream: stream(5, 0), copies: 2, stores: []shortcopy.Member{holds("node-b", 10, 5, 5), free}, want: full},
		"the one that has it, which is full":  {stream: stream(5, 0), copies: 3, stores: []shortcopy.Member{holds("node-a", 5, 5, 5), holds("node-b", -1, 0, 0), free}},
		"streams switched off there":          {stream: stream(5, 0), copies: 3, stores: []shortcopy.Member{{Node: "node-b", Off: true}, free}},
		"one that doesn't run":                {stream: stream(5, 0), copies: 3, stores: []shortcopy.Member{free}, offline: []string{"node-b"}},
		"one that runs, and hasn't said":      {stream: stream(5, 0), copies: 2, stores: []shortcopy.Member{free}, want: "node-b hasn't said how much room it has"},
		"a ceiling that another has room for": {stream: stream(1, 6), copies: 2, stores: []shortcopy.Member{holds("node-b", 10, 1, 5), free}},
		"a ceiling that one of both has no room for": {stream: stream(1, 6), copies: 3, stores: []shortcopy.Member{holds("node-b", 10, 1, 5), free},
			want: "node-b has too little room for the 6.0 GiB that it may come to hold"},
		"a ceiling that neither has room for": {stream: stream(1, 6), copies: 2,
			stores: []shortcopy.Member{holds("node-b", 10, 5, 1), holds("node-c", 10, 1, 5)},
			want:   "node-b and node-c have too little room for the 6.0 GiB that it may come to hold"},
		"fewer servers than copies": {stream: stream(1, 0), copies: 5, stores: []shortcopy.Member{holds("node-b", 10, 1, 1), free},
			want: "the broker has 3 servers, and each copy takes one of its own"},
		"one that has promised too much": {stream: stream(1, 0), copies: 2, stores: []shortcopy.Member{holds("node-b", 10, 1, 11), free},
			want: "node-b may store 10.0 GiB, less than the 11.0 GiB that its streams may take together" + more},
		"a ceiling, and one that has promised too much": {stream: stream(1, 6), copies: 2, stores: []shortcopy.Member{holds("node-b", 10, 1, 11), free}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			group := groupOf("node-a", "node-b", "node-c")
			for i := range group.Peers {
				group.Peers[i].Offline = slices.Contains(tc.offline, group.Peers[i].Name)
			}
			// The one that has it says so too, where a case gives it nothing else to say.
			if got := membersOf(group.Peers, append(tc.stores, holds("node-a", -1, 0, 0)), nil).hinders(tc.stream, tc.copies); got != tc.want {
				t.Errorf("for %d copies it lacks %q, want %q", tc.copies, got, tc.want)
			}
		})
	}
	var nobody *brokerMembers
	if got := nobody.hinders(stream(5, 5), 3); got != "" {
		t.Errorf("where there is nobody to ask it lacks %q", got)
	}
}

// NO COPY IS GIVEN UP THAT MAY BE THE LAST WHOLE ONE: the broker keeps its leader's, compares none and deletes the others for good. So each
// that may lead has to be known to hold all that any other does. One that is away, written no more or still being filled can't,
// and holds nothing more than one that is known to be whole. What is given up of the copies that were only asked for is nobody's loss.
//
// Mutations: go by the leader's copy alone, or by any that is whole; wait for one that can't lead though another is whole; let it go where none
// is; pass over who doesn't say, or who hasn't opened its copy; ask it of a stream that keeps all it surely has.
func TestNoCopyIsGivenUpThatMayBeTheLastWholeOne(t *testing.T) {
	t.Parallel()
	const (
		unknown = "'s copy isn't known to hold all that the others do, and could be the one that stays"
		away    = " is away, and may hold what the others lack: start it, or remove it for good with `crewlet fleet remove`"
		stopped = " no longer writes its copy, which may hold what the others lack: restart it with `crewlet fleet restart "
	)
	type has = shortcopy.Copy
	whole, unsure, filled := has{Last: 100, Whole: true}, has{Last: 100}, has{Last: 10}
	for name, tc := range map[string]struct {
		copies  map[string]has // by each server that says
		off     string
		closed  *shortcopy.Member // one that runs without having opened its copy
		offline []string
		gone    string // from the broker's group, though the stream still counts it
		most    uint64 // the stream's own ceiling
		to      int    // 1 where it is 0
		want    string
	}{
		"each of them whole":                                  {copies: map[string]has{"node-a": whole, "node-b": whole, "node-c": whole}},
		"the leader's not known to be":                        {copies: map[string]has{"node-a": unsure, "node-b": whole, "node-c": whole}, want: "node-a" + unknown},
		"another's not known to be":                           {copies: map[string]has{"node-a": whole, "node-b": whole, "node-c": unsure}, to: 2, want: "node-c" + unknown},
		"none known to be":                                    {copies: map[string]has{"node-a": unsure, "node-b": unsure, "node-c": filled}, want: "node-a" + unknown},
		"one still being filled":                              {copies: map[string]has{"node-a": whole, "node-b": filled, "node-c": whole}},
		"one away, and the others whole":                      {copies: map[string]has{"node-a": whole, "node-b": whole}, offline: []string{"node-c"}},
		"one away, and none known to be whole":                {copies: map[string]has{"node-a": unsure, "node-b": unsure}, offline: []string{"node-c"}, want: "node-c" + away},
		"two away":                                            {copies: map[string]has{"node-a": unsure}, offline: []string{"node-c", "node-b"}, want: "node-b" + away},
		"one that is out of the broker, and the others whole": {copies: map[string]has{"node-a": whole, "node-b": whole}, gone: "node-c"},
		"one that is out of the broker, and none known to be": {copies: map[string]has{"node-a": unsure, "node-b": unsure}, gone: "node-c",
			want: "the server " + raftpeer.IDOf("node-c") + away},
		"the one that led away":                      {copies: map[string]has{"node-b": whole, "node-c": whole}, offline: []string{"node-a"}, want: "node-a" + away},
		"one written no more, and the others whole":  {copies: map[string]has{"node-a": whole, "node-b": {Last: 90, Stopped: true}, "node-c": whole}},
		"one written no more, and none known to be":  {copies: map[string]has{"node-a": unsure, "node-b": {Last: 100, Stopped: true}, "node-c": unsure}, want: "node-b" + stopped + "node-b`"},
		"one with its streams off, none known to be": {copies: map[string]has{"node-a": unsure, "node-b": unsure}, off: "node-c", want: "node-c" + stopped + "node-c`"},
		"one that doesn't say":                       {copies: map[string]has{"node-a": whole, "node-b": whole}, want: "node-c doesn't answer. If it hangs, it goes on with the copy it loses, so end it on its machine; if it is down, this goes on within minutes"},
		"one not opened, and the others whole":       {copies: map[string]has{"node-a": whole, "node-b": whole}, closed: &shortcopy.Member{Node: "node-c", Limit: -1}},
		"one not opened, and none known to be": {copies: map[string]has{"node-a": unsure, "node-b": unsure}, closed: &shortcopy.Member{Node: "node-c", Limit: -1},
			want: "node-c hasn't opened its copy, which may hold what the others lack: restart it with `crewlet fleet restart node-c`"},
		"one not opened for want of room": {copies: map[string]has{"node-a": unsure, "node-b": unsure},
			closed: &shortcopy.Member{Node: "node-c", Limit: 1 << 30, Reserved: 2 << 30},
			want: "node-c hasn't opened its copy, which may hold what the others lack: it may store 1.0 GiB, less than the 2.0 GiB that its streams may " +
				"take together: give it a larger volume, or more `stream.store_max_bytes` where that is set, and restart it"},
		"one not opened, whose ceiling it has no room for": {copies: map[string]has{"node-a": unsure, "node-b": unsure}, most: 3 << 30,
			closed: &shortcopy.Member{Node: "node-c", Limit: 4 << 30, Reserved: 2 << 30},
			want: "node-c hasn't opened its copy, which may hold what the others lack: it may store 4.0 GiB, less than the 5.0 GiB that its streams may " +
				"take together: give it a larger volume, or more `stream.store_max_bytes` where that is set, and restart it"},
		"none known to be, and as many as it surely has": {copies: map[string]has{"node-a": unsure, "node-b": unsure, "node-c": filled}, to: 3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			group := groupOf("node-a", "node-b", "node-c")
			for i := range group.Peers {
				group.Peers[i].Offline = slices.Contains(tc.offline, group.Peers[i].Name)
			}
			group.Peers = slices.DeleteFunc(group.Peers, func(p jetstream.MetaPeer) bool { return p.Name == tc.gone })
			var stores []shortcopy.Member
			for node, copied := range tc.copies {
				stores = append(stores, shortcopy.Member{Node: node, Limit: -1, Copies: map[string]has{"A": copied}})
			}
			if tc.off != "" {
				stores = append(stores, shortcopy.Member{Node: tc.off, Off: true})
			}
			if tc.closed != nil {
				stores = append(stores, *tc.closed)
			}
			s := jetstream.FleetStream{Name: "A", Copies: 5, Sure: 3, Last: 100, MaxBytes: tc.most, On: peersOf("node-a", "node-b", "node-c")}
			if got := membersOf(group.Peers, stores, []jetstream.FleetStream{s}).hinders(s, max(tc.to, 1)); got != tc.want {
				t.Errorf("it can't give one up as %q, want %q", got, tc.want)
			}
		})
	}
}

// WHAT IS STILL TO COME TO A SERVER COUNTS AS IF IT WERE THERE: the copies that it is being given, those that it was given while it
// was away, of which it has nothing yet, and a larger ceiling that it hasn't taken. Each would be filled up else while the room that they
// take still looks free.
//
// Mutations: go by what a server holds now; count what it has of a copy twice; leave the ceiling of one that isn't there yet out, or what
// one lacks of it; count a stream for a server that has no part in it; let a larger ceiling of one's own make up for another's.
func TestWhatIsStillToComeToAServerCounts(t *testing.T) {
	t.Parallel()
	group := groupOf("node-a", "node-b", "node-c")
	stores := []shortcopy.Member{
		{Node: "node-a", Limit: 100, Stored: 60, Copies: map[string]shortcopy.Copy{"A": {Bytes: 30, MaxBytes: 40}, "B": {Bytes: 30, MaxBytes: 60}}},
		{Node: "node-b", Limit: 100, Stored: 10, Reserved: 7, Copies: map[string]shortcopy.Copy{"A": {Bytes: 10, MaxBytes: 25}}},
		{Node: "node-c", Limit: 100, Stored: 5},
	}
	streams := []jetstream.FleetStream{
		{Name: "A", Bytes: 30, MaxBytes: 40, On: peersOf("node-a", "node-b")},
		{Name: "B", Bytes: 30, MaxBytes: 50, On: peersOf("node-a", "node-b")},
		{Name: "C", Bytes: 3, On: peersOf("node-c", "node-z")},
	}
	b := membersOf(group.Peers, stores, streams)
	said := func() string {
		var out []string
		for _, server := range fleetServers {
			m := b.says[raftpeer.IDOf(server)]
			out = append(out, fmt.Sprintf("%s %d %d", server, m.stored(), m.reserved()))
		}
		return strings.Join(out, ", ")
	}
	if got, want := said(), "node-a 60 0, node-b 60 72, node-c 8 0"; got != want {
		t.Errorf("with what is still to come they hold %q, want %q", got, want)
	}
	b.gives(jetstream.FleetStream{Name: "D", Bytes: 20, MaxBytes: 25, On: peersOf("node-a")}, 2)
	b.gives(jetstream.FleetStream{Name: "E", Bytes: 1, On: peersOf("node-c")}, 5)
	if got, want := said(), "node-a 61 0, node-b 61 72, node-c 28 25"; got != want {
		t.Errorf("given two more, the first to the one with the most room, they hold %q, want %q", got, want)
	}
	b.grown(streams[0], 45)
	b.grown(streams[1], 30)
	if got, want := said(), "node-a 61 -15, node-b 61 57, node-c 28 25"; got != want {
		t.Errorf("with one stream made larger by 5 and one smaller by 20 they hold %q, want %q", got, want)
	}
}

// A STREAM GETS LARGER ONCE EACH OF ITS SERVERS HAS THE ROOM: each holds that against its own store, by what its own copy may take now,
// and one that lacks it goes on with that alone. So does the one that leads the broker's metadata by what the stream may, for all of
// them.
//
// Mutations: go by the stream's ceiling for a server that refused it, or count what that one lacks twice; hold one to what it has had all
// along; pass over the one that leads, or one that is still to open its copy; have a server without a part in it, without a limit or
// with its streams off keep it small; let a smaller size wait for room; ask for a byte more than it takes.
func TestAStreamGetsLargerOnceEachServerHasTheRoom(t *testing.T) {
	t.Parallel()
	const more = ": give it a larger volume, or more `stream.store_max_bytes` where that is set, and restart it"
	// A server that may store limit, has promised reserved of it, and lets its copy take own, 0 for one that it hasn't opened.
	says := func(node string, limit, reserved, own int64) shortcopy.Member {
		m := shortcopy.Member{Node: node, Limit: limit << 30, Reserved: reserved << 30, Copies: map[string]shortcopy.Copy{}}
		if own > 0 {
			m.Copies["A"] = shortcopy.Copy{MaxBytes: own << 30}
		}
		return m
	}
	for name, tc := range map[string]struct {
		says  shortcopy.Member // what one says beside node-a, which has all the room there is, as node-b has a copy too
		leads string           // node-a where it is empty
		is    uint64
		to    int64
		want  string
	}{
		"just the room":                                       {says: says("node-b", 10, 6, 4), is: 4, to: 8},
		"too little":                                          {says: says("node-b", 10, 7, 4), is: 4, to: 8, want: "node-b has room for 3 GiB more" + more},
		"none left":                                           {says: says("node-b", 10, 10, 4), is: 4, to: 8, want: "node-b has no room for more" + more},
		"none left, and a smaller size":                       {says: says("node-b", 10, 10, 4), is: 4, to: 2},
		"a first ceiling, with too little":                    {says: says("node-b", 10, 7, 0), to: 8, want: "node-b has room for 3 GiB more" + more},
		"one that refused it, and has the room now":           {says: says("node-b", 10, 6, 4), is: 8, to: 8},
		"one that refused it, and lacks it still":             {says: says("node-b", 10, 7, 4), is: 8, to: 8, want: "node-b has room for 3 GiB more" + more},
		"one that refused a smaller size":                     {says: says("node-b", 10, 9, 8), is: 4, to: 6},
		"more promised than it may store, and a smaller size": {says: says("node-b", 10, 12, 4), is: 4, to: 3},
		"one that hasn't said":                                {says: says("node-c", 90, 0, 0), is: 4, to: 8},
		"one that is still to open its copy":                  {says: says("node-b", 10, 3, 0), is: 4, to: 8, want: "node-b has room for 7 GiB more" + more},
		"one without a limit":                                 {says: says("node-b", -1, 90, 4), is: 4, to: 8},
		"one whose streams are off":                           {says: shortcopy.Member{Node: "node-b", Off: true}, is: 4, to: 8},
		"one that has no part in it":                          {says: says("node-c", 10, 10, 0), is: 4, to: 8},
		"the one that leads them, with no part":               {says: says("node-c", 10, 7, 0), leads: "node-c", is: 4, to: 8, want: "node-c has room for 3 GiB more" + more},
		"the one that leads them, with the room":              {says: says("node-c", 10, 6, 0), leads: "node-c", is: 4, to: 8},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			group := groupOf("node-a", "node-b", "node-c")
			for i := range group.Peers {
				group.Peers[i].Leader = group.Peers[i].Name == cmp.Or(tc.leads, "node-a")
			}
			s := jetstream.FleetStream{Name: "A", Copies: 2, Sure: 2, MaxBytes: tc.is << 30, On: peersOf("node-a", "node-b")}
			stores := []shortcopy.Member{says("node-a", 90, 4, int64(tc.is)), tc.says}
			if got := membersOf(group.Peers, stores, []jetstream.FleetStream{s}).tight(s, tc.to<<30); got != tc.want {
				t.Errorf("it can't have %d GiB as %q, want %q", tc.to, got, tc.want)
			}
		})
	}
	var nobody *brokerMembers
	if got := nobody.tight(jetstream.FleetStream{Name: "A"}, 1<<40); got != "" {
		t.Errorf("where there is nobody to ask it can't get larger as %q", got)
	}
	s := jetstream.FleetStream{Name: "A", Copies: 2, Sure: 2, MaxBytes: 4 << 30, On: peersOf("node-a", "node-b")}
	b := membersOf(groupOf("node-a", "node-b", "node-c", "node-d").Peers, []shortcopy.Member{says("node-a", 90, 4, 4), says("node-b", 10, 7, 4),
		says("node-c", 10, 9, 0), {Node: "node-d", Off: true}}, []jetstream.FleetStream{s})
	if node, bytes := b.left(s); node != "node-b" || bytes != 3<<30 {
		t.Errorf("its servers have at least %d bytes left, on %q, want 3 GiB on node-b", bytes, node)
	}
}

// EACH SERVER TAKES A CHANGE FOR ITSELF, and one that may store less than its streams may take takes none, whatever it is: its copy would
// stay as it was, and closed once it restarts. So nothing is changed about a stream that such a one has a copy of, nor about any while
// it leads the broker's metadata, nor before every server that has one said. Only what somebody takes back goes all the same: a
// copy that is still being made is the first to go, unless another's server may hang ([brokerMembers.hangs]).
//
// Mutations: go by what is still to come to a server; go by what it holds; pass over the one that leads, or who hasn't said; have a server
// that has no part in the stream keep it as it is; let a copy that is there go with those that are taken back, or wait for one
// that is being made.
func TestNothingIsChangedThatAServerWouldRefuse(t *testing.T) {
	t.Parallel()
	const (
		more   = ": give it a larger volume, or more `stream.store_max_bytes` where that is set, and restart it"
		silent = "node-c doesn't answer. If it hangs, it goes on with the copy it loses, so end it on its machine; if it is down, this goes on within minutes"
	)
	short := func(node string) string {
		return node + " may store 1.0 GiB, less than the 2.0 GiB that its streams may take together" + more
	}
	says := func(node string, limit, stored, reserved int64, last uint64) shortcopy.Member {
		m := shortcopy.Member{Node: node, Limit: limit << 30, Stored: stored << 30, Reserved: reserved << 30, Copies: map[string]shortcopy.Copy{}}
		if last > 0 {
			m.Copies["A"] = shortcopy.Copy{Last: last, Whole: last == 100}
		}
		return m
	}
	whole, room := uint64(100), []shortcopy.Member{says("node-a", 9, 1, 2, 100), says("node-b", 9, 1, 2, 100), says("node-c", 9, 1, 2, 100)}
	with := func(m shortcopy.Member) []shortcopy.Member {
		out := slices.Clone(room)
		out[slices.IndexFunc(out, func(is shortcopy.Member) bool { return is.Node == m.Node })] = m
		return out
	}
	taken := jetstream.FleetStream{Name: "A", Copies: 3, Sure: 1, Last: whole, On: peersOf("node-a", "node-b", "node-c")}
	joins := taken
	joins.Joins = peersOf("node-c")
	for name, tc := range map[string]struct {
		stream  jetstream.FleetStream // three whole copies where it has no name
		stores  []shortcopy.Member
		leads   string // node-a where it is empty
		offline string
		other   string // why anything else can't be changed about it
		three   string // why it can't have three copies, or keep them
		one     string // why it can't have one
	}{
		"room at each":                     {stores: room},
		"one has promised too much":        {stores: with(says("node-b", 1, 0, 2, 100)), other: short("node-b"), three: short("node-b"), one: short("node-b")},
		"as much as it may":                {stores: with(says("node-b", 2, 0, 2, 100))},
		"one holds more than it may":       {stores: with(says("node-b", 1, 2, 1, 100))},
		"one of those that has none of it": {stores: with(says("node-b", 1, 0, 2, 0))},
		"the one that leads them has none": {stores: with(says("node-b", 1, 0, 2, 0)), leads: "node-b", other: short("node-b"), three: short("node-b"), one: short("node-b")},
		"one hasn't said":                  {stores: room[:2], other: "node-c hasn't said how much room it has", three: "node-c hasn't said how much room it has", one: silent},
		"one is away":                      {stores: room[:2], offline: "node-c"},
		"one that has no part in it hasn't said": {stream: jetstream.FleetStream{Name: "A", Copies: 1, Sure: 1, Last: whole, On: peersOf("node-a")}, stores: room[:2],
			three: "node-c hasn't said how much room it has"},
		"one is still to have its copy":    {stream: taken, stores: with(says("node-b", 1, 0, 2, 0))},
		"its copy is still being made":     {stream: taken, stores: with(says("node-b", 1, 0, 2, 40)), other: short("node-b"), three: short("node-b")},
		"its copy is there by now":         {stream: taken, stores: with(says("node-b", 1, 0, 2, 100)), other: short("node-b"), three: short("node-b"), one: short("node-b")},
		"one hasn't said, and may go":      {stream: taken, stores: room[:2], other: "node-c hasn't said how much room it has", three: "node-c hasn't said how much room it has", one: silent},
		"one hasn't said, and is to join":  {stream: joins, stores: room[:2], other: "node-c hasn't said how much room it has", three: "node-c hasn't said how much room it has"},
		"a stream that none of them is on": {stream: jetstream.FleetStream{Name: "B", Copies: 1, Sure: 1}, stores: with(says("node-b", 1, 0, 2, 100)), three: short("node-b")},
		"a ceiling that is to come to it":  {stream: jetstream.FleetStream{Name: "A", Copies: 3, Sure: 3, Last: whole, MaxBytes: 20 << 30, On: peersOf("node-a", "node-b", "node-c")}, stores: with(says("node-b", 9, 1, 2, 0)), leads: "node-b"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			group := groupOf("node-a", "node-b", "node-c")
			for i := range group.Peers {
				group.Peers[i].Offline = group.Peers[i].Name == tc.offline
				group.Peers[i].Leader = group.Peers[i].Name == cmp.Or(tc.leads, "node-a")
			}
			s := tc.stream
			if s.Name == "" {
				s = jetstream.FleetStream{Name: "A", Copies: 3, Sure: 3, Last: whole, On: peersOf("node-a", "node-b", "node-c")}
			}
			b := membersOf(group.Peers, tc.stores, []jetstream.FleetStream{s})
			for what, got := range map[string][2]string{"anything": {b.refuses(s, false, ""), tc.other}, "three copies": {b.hinders(s, 3), tc.three},
				"one": {b.hinders(s, 1), tc.one}} {
				if got[0] != got[1] {
					t.Errorf("it can't have %s as %q, want %q", what, got[0], got[1])
				}
			}
		})
	}
	var nobody *brokerMembers
	if got := nobody.refuses(taken, false, ""); got != "" {
		t.Errorf("where there is nobody to ask it can't be changed as %q", got)
	}
}

// A SERVER THAT ITS STREAM'S LEADER DOESN'T HEAR MAY HANG, by all that anybody knows, and so may one that doesn't answer; but not one that
// says itself that it has no part in the stream any more, since its disk failed.
//
// Mutations: go by the leader alone, or by the server's own word alone; take one that says nothing for one that has no part.
func TestWhoMayHangWithItsCopy(t *testing.T) {
	t.Parallel()
	const (
		it      = "node-b"
		unheard = "the server that leads it doesn't hear node-b. If it hangs, it goes on with the copy it loses, so end it on its machine; if it is down, this goes on within minutes"
		silent  = "node-b doesn't answer. If it hangs, it goes on with the copy it loses, so end it on its machine; if it is down, this goes on within minutes"
	)
	says := func(of map[string]shortcopy.Copy) []shortcopy.Member {
		return []shortcopy.Member{{Node: it, Copies: of}}
	}
	writes, behind := map[string]shortcopy.Copy{"A": {Last: 100}}, map[string]shortcopy.Copy{"A": {Last: 10}}
	stopped := map[string]shortcopy.Copy{"A": {Last: 10, Stopped: true}}
	for name, tc := range map[string]struct {
		says  []shortcopy.Member
		heard bool
		want  string
	}{
		"neither heard nor answering":          {want: unheard},
		"it says that it writes its copy":      {says: says(writes), want: unheard},
		"it says that it is behind":            {says: says(behind), want: unheard},
		"it says that it writes it no longer":  {says: says(stopped)},
		"it says that it hasn't opened it":     {says: says(nil)},
		"it says that its streams are off":     {says: []shortcopy.Member{{Node: it, Off: true}}},
		"it is heard, and doesn't answer":      {heard: true, want: silent},
		"it is heard, and writes its copy":     {says: says(writes), heard: true},
		"it is heard, and is behind":           {says: says(behind), heard: true},
		"it is heard, and writes it no longer": {says: says(stopped), heard: true},
	} {
		s := jetstream.FleetStream{Name: "A", Last: 100, On: peersOf("node-a", it, "node-c"), Unheard: peersOf("node-c")}
		if !tc.heard {
			s.Unheard = peersOf("node-c", it)
		}
		if got := membersOf(groupOf("node-a", it, "node-c").Peers, tc.says, nil).hangs(s, raftpeer.IDOf(it)); got != tc.want {
			t.Errorf("%s: its copy stays as %q, want %q", name, got, tc.want)
		}
	}
}

// NO COPY IS TAKEN OFF A SERVER THAT MAY HANG, WHICHEVER WAY IT WOULD GO: moved to another, given up of those that count, or taken back of those
// that were only asked for, where the broker picks whose goes and that server is as likely as any. One that is taken for gone keeps nothing up.
//
// Mutations: hold any one of the ways to less; look at the leader alone where the broker picks; wait for one that is away, or still joins; say
// more than a record of the fleet's settings takes.
func TestNoCopyIsTakenOffAServerThatMayHang(t *testing.T) {
	t.Parallel()
	const it, end = "node-b", ". If it hangs, it goes on with the copy it loses, so end it on its machine; if it is down, this goes on within minutes"
	for name, tc := range map[string]struct {
		unheard, silent, away, joins bool
		want                         string
	}{
		"it is heard, and answers":   {},
		"it isn't heard":             {unheard: true, want: "the server that leads it doesn't hear node-b" + end},
		"it doesn't answer":          {silent: true, want: "node-b doesn't answer" + end},
		"neither":                    {unheard: true, silent: true, want: "the server that leads it doesn't hear node-b" + end},
		"neither, and it is away":    {unheard: true, silent: true, away: true},
		"it joins, and answers":      {joins: true},
		"it joins, and says nothing": {joins: true, silent: true},
	} {
		s := jetstream.FleetStream{Name: "A", Copies: 3, Sure: 3, Last: 100, On: peersOf("node-a", it, "node-c")}
		if tc.unheard {
			s.Unheard = peersOf(it)
		}
		if tc.joins {
			s.Joins = peersOf(it)
		}
		var stores []shortcopy.Member
		group := groupOf("node-a", it, "node-c", "node-d")
		for i, peer := range group.Peers {
			group.Peers[i].Offline = peer.Name == it && tc.away
			if peer.Name != it || !tc.silent {
				stores = append(stores, shortcopy.Member{Node: peer.Name, Limit: -1, Copies: map[string]shortcopy.Copy{"A": {Last: 100, Whole: true}}})
			}
		}
		b := membersOf(group.Peers, stores, nil)
		asked := s
		asked.Sure = 2
		ways := map[string]string{"moved": b.holdsBack(s, raftpeer.IDOf(it)), "given up": b.hinders(s, 2), "taken back": b.hinders(asked, 2)}
		if tc.joins {
			delete(ways, "given up") // It is none of those that count yet.
		}
		for way, got := range ways {
			if got != tc.want {
				t.Errorf("%s: it can't be %s as %q, want %q", name, way, got, tc.want)
			}
		}
	}
	// What to do stands at the end, so it isn't to be cut there.
	node, stream := "a-company-of-many-nodes-node-12", "KV_crewlet_fleet_settings_state"
	why := membersOf(groupOf(node).Peers, nil, nil).hinders(jetstream.FleetStream{Name: stream, Copies: 3, Sure: 2, On: peersOf(node), Unheard: peersOf(node)}, 2)
	if says := cantKeep(map[string]string{stream: why, "Z": why}, "2 copies"); !strings.Contains(says, node) || coord.TextBytes(says) > coord.MaxFleetSettingWaitsBytes {
		t.Errorf("a record of the fleet's settings takes %d bytes of it, and not %q", coord.MaxFleetSettingWaitsBytes, says)
	}
}

// WHAT A SERVER'S OWN COPY HAS IS ITS OWN TO SAY, and is as it was where it says nothing: one that refused a change hasn't taken it by
// missing a look. One that is away has no say in what the stream has.
//
// Mutations: forget one that doesn't say; take one whose streams are off for one that has nothing; count one that is away; take a copy that
// isn't opened for one that is.
func TestAServersOwnCopyIsAsItSays(t *testing.T) {
	t.Parallel()
	group := groupOf("node-a", "node-b", "node-c")
	s := jetstream.FleetStream{Name: "A", Last: 100, On: peersOf("node-a", "node-b", "node-c")}
	has := func(age time.Duration) shortcopy.Copy { return shortcopy.Copy{Last: 100, MaxAge: age} }
	store := func(node string, age time.Duration) shortcopy.Member {
		return shortcopy.Member{Node: node, Limit: -1, Copies: map[string]shortcopy.Copy{"A": has(age)}}
	}
	own := membersOf(group.Peers, []shortcopy.Member{store("node-a", 1), store("node-b", 2), {Node: "node-c", Limit: -1}}, nil).own(s, nil)
	want := map[string]ownCopy{"node-a": {Copy: has(1), open: true}, "node-b": {Copy: has(2), open: true}, "node-c": {}}
	if !maps.Equal(own, want) {
		t.Fatalf("they have %+v, want %+v", own, want)
	}
	if later := membersOf(group.Peers, []shortcopy.Member{store("node-a", 3), {Node: "node-b", Off: true}}, nil).own(s, own); !maps.Equal(later,
		map[string]ownCopy{"node-a": {Copy: has(3), open: true}, "node-b": want["node-b"], "node-c": want["node-c"]}) {
		t.Errorf("with one that says nothing, and one whose streams are off, they have %+v", later)
	}
	group.Peers[1].Offline, group.Peers[2].Offline = true, true
	if away := membersOf(group.Peers, []shortcopy.Member{store("node-a", 3)}, nil).own(s, own); len(away) != 1 {
		t.Errorf("with two away they have %+v, want what node-a has", away)
	}
	var nobody *brokerMembers
	if got := nobody.own(s, own); len(got) != 0 {
		t.Errorf("where there is nobody to ask they have %+v", got)
	}
}

// A NODE ASKS WHOEVER IS IN THE BROKER, and one that is hears it from the others itself: each answer names who is in it and what each of them
// stores. A server alone has nobody to give a copy to, and somebody else's broker is theirs to look after: neither is an error, and nothing
// is held against a room that nobody told.
//
// Mutations: ask nobody on a node that has no part in it; take a server alone, or somebody else's broker, for one that doesn't answer; take one
// that answers with nothing for one that has room.
func TestTheServersAreAskedOfAMember(t *testing.T) {
	t.Parallel()
	fleet := newBrokerFleet(t)
	stores := []shortcopy.Member{{Node: "node-a", Limit: 10 << 30, Copies: map[string]shortcopy.Copy{"A": {Last: 7, Bytes: 9, Stopped: true}}},
		{Node: "node-b", Off: true}}
	a := &fakeMember{group: groupOf("node-a", "node-b"), stores: stores}
	own := fleet.node(t, member("node-a", placement.RoleData), a)
	leaf := fleet.node(t, placement.NodeProfile{ID: "leaf-1", Roles: placement.Roles(placement.RoleWorkers), Broker: placement.BrokerLeaf}, nil)
	for name, e := range map[string]*Engine{"the member": own, "another node": leaf} {
		b, err := e.FleetBroker().members(t.Context(), nil, 0)
		if err != nil || b == nil || len(b.peers) != 2 || len(b.says) != 2 {
			t.Fatalf("%s hears (%+v, %v)", name, b, err)
		}
		if is := b.says[raftpeer.IDOf("node-a")]; is.Limit != 10<<30 || is.Copies["A"] != stores[0].Copies["A"] || !b.says[raftpeer.IDOf("node-b")].Off {
			t.Errorf("%s hears %+v, want %+v", name, b.says, stores)
		}
	}
	a.stores, a.storesOK = nil, errStoreDown
	for name, e := range map[string]*Engine{"the member": own, "another node": leaf} {
		if b, err := e.FleetBroker().members(t.Context(), nil, 0); b != nil || err == nil || !strings.Contains(err.Error(), errStoreDown.Error()) {
			t.Errorf("where it can't be read %s hears (%+v, %v)", name, b, err)
		}
	}

	alone := newBrokerFleet(t).node(t, member("node-a", placement.RoleData), &fakeMember{groupOK: jetstream.ErrNoMetaGroup})
	client := newBrokerFleet(t).node(t, placement.NodeProfile{ID: "node-a", Roles: placement.Roles(placement.RoleData),
		Broker: placement.BrokerClient}, nil)
	for name, e := range map[string]*Engine{"a server alone": alone, "somebody else's broker": client} {
		if b, err := e.FleetBroker().members(t.Context(), nil, 0); b != nil || err != nil {
			t.Errorf("of %s it hears (%+v, %v)", name, b, err)
		}
	}
	nobody := newBrokerFleet(t).node(t, placement.NodeProfile{ID: "leaf-1", Roles: placement.Roles(placement.RoleWorkers),
		Broker: placement.BrokerLeaf}, nil)
	if b, err := nobody.FleetBroker().members(t.Context(), nil, 0); b != nil || err == nil {
		t.Errorf("with no member that runs it hears (%+v, %v)", b, err)
	}
}

// WHICH COPIES ARE WHOLE ONLY A SERVER TELLS THAT HAS ONE ITSELF, so the others are asked as well where one is to be given up, until one of them
// can tell. Where none can, or the rest say nothing, what the first said stands.
//
// Mutations: go by the first that answers, or where it hasn't heard one of them; ask the others whatever is wanted; go by the last; take what
// one of them can't tell for an error.
func TestTheOthersAreAskedWhichCopiesAreWhole(t *testing.T) {
	t.Parallel()
	says := func(limit int64, whole bool) *fakeMember {
		copied := map[string]shortcopy.Copy{"A": {Last: 100, Whole: whole}}
		return &fakeMember{group: groupOf("node-a", "node-b", "node-c"), stores: []shortcopy.Member{{Node: "node-a", Limit: limit},
			{Node: "node-b", Limit: limit, Copies: copied}, {Node: "node-c", Limit: limit, Copies: maps.Clone(copied)}}}
	}
	streams := []jetstream.FleetStream{{Name: "A", Copies: 2, Sure: 2, Last: 100, On: peersOf("node-b", "node-c")}}
	deaf := says(1, true)
	deaf.stores = deaf.stores[:2]
	for name, tc := range map[string]struct {
		first  *fakeMember // one that can tell of no copy where it is nil
		other  *fakeMember
		copies int
		want   bool
	}{
		"one of the others can tell": {other: says(2, true), copies: 1, want: true},
		"the first hasn't heard one": {first: deaf, other: says(1, true), copies: 1, want: true},
		"none can":                   {other: says(2, false), copies: 1},
		"the other can't be read":    {other: &fakeMember{groupOK: errStoreDown}, copies: 1},
		"no copy is to be given up":  {other: says(2, true), copies: 2},
		"nobody set how many":        {other: says(2, true)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet := newBrokerFleet(t)
			asks := fleet.node(t, member("node-a", placement.RoleData), cmp.Or(tc.first, says(1, false)))
			fleet.node(t, member("node-b", placement.RoleData), tc.other)
			b, err := asks.FleetBroker().members(t.Context(), streams, tc.copies)
			if err != nil {
				t.Fatal(err)
			}
			for _, node := range fleetServers[1:] {
				if is := b.says[raftpeer.IDOf(node)]; is.Copies["A"].Whole != tc.want || is.Limit != 1 {
					t.Errorf("%s is said to have %+v, want whole %v, and the rest as the first said", node, is, tc.want)
				}
			}
		})
	}
}
