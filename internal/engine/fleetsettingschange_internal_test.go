package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/auth/authtest"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/shortcopy"
)

// fleetAsks is a change of the fleet's settings by ada to what patch gives.
func fleetAsks(patch string) FleetSettingsChange {
	return FleetSettingsChange{Patch: json.RawMessage(patch), By: ada}
}

// serversOf is a fleet whose broker's servers are nodes, the first of them the node that is asked, and those of offline not
// answering the others.
func serversOf(t *testing.T, nodes []string, offline ...string) (*brokerFleet, *Engine) {
	t.Helper()
	fleet, group := newBrokerFleet(t), groupOf(nodes...)
	for i := range group.Peers {
		group.Peers[i].Offline = slices.Contains(offline, group.Peers[i].Name)
	}
	seen := &fakeMember{group: group}
	if len(nodes) == 1 {
		seen = &fakeMember{groupOK: jetstream.ErrNoMetaGroup}
	}
	for _, node := range nodes {
		if !slices.Contains(offline, node) {
			fleet.node(t, member(node, placement.RoleData), seen)
			fleet.restsOn(t, node, 0)
		}
	}
	return fleet, fleet.engine(nodes[0])
}

// restsOn has node, which holds its presence, say that it goes by copies of each stream.
func (f *brokerFleet) restsOn(t *testing.T, node string, copies int) {
	t.Helper()
	held, err := f.leases.ListLive(t.Context(), coord.ClassNode)
	if err != nil {
		t.Fatal(err)
	}
	for _, lease := range held {
		if id, ok := coord.NodeID(lease.Resource); !ok || id != node {
			continue
		}
		if err := coordtest.PutNodeStatus(t.Context(), f.record, coord.NodeStatusRecord{Node: node, Epoch: lease.Epoch,
			At: time.Now(), Infra: coord.NodeInfra{RestsOnCopies: copies}}); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Fatalf("%s holds no presence", node)
}

// kept is the fleet's record as it stands: its version, who wrote it last, and what it holds.
func (f *brokerFleet) kept(t *testing.T) (uint64, string, string) {
	t.Helper()
	set, _, err := f.record.FleetSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return set.Version, set.By, string(set.Settings)
}

// warned is each warning's setting and words, a line each.
func warned(warnings []config.CheckedWarning) string {
	var lines []string
	for _, w := range warnings {
		lines = append(lines, w.Path+": "+w.Message)
	}
	return strings.Join(lines, "\n")
}

// WHAT THE FLEET IS TO HAVE IS SAID BESIDE HOW FAR IT HAS COME, and a change that nobody has looked at yet as one: what the duty
// wrote of an earlier one says nothing of it. A setting that nobody set wants nothing, so it is met however its streams stand.
//
// Mutations: take the word on an earlier change for this one's; call one that nobody set unmet; say that all have it while one
// lacks it; leave a setting out that nobody set.
func TestWhatTheFleetHasSetIsSaidWithHowFarItHasCome(t *testing.T) {
	t.Parallel()
	fleet, e := serversOf(t, []string{"node-a", "node-b", "node-c"})
	said := func() FleetSettingsSaid {
		t.Helper()
		out, err := e.FleetSettings().Said(t.Context())
		if every := len(fleetSettingTable()) + len(filesPaths()); err != nil || len(out.Settings) != every {
			t.Fatalf("Said = (%+v, %v), want each of %d settings", out, err, every)
		}
		return out
	}
	looked := func(of uint64, at coord.FleetSettingState) {
		t.Helper()
		was, _, err := fleet.record.FleetSettingsState(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, ok, err := fleet.record.SetFleetSettingsState(t.Context(), coord.FleetSettingsState{Of: of, Node: "node-b",
			At: time.Now().UTC(), Settings: map[string]coord.FleetSettingState{fleetCopies: at}, Version: was.Version}); err != nil || !ok {
			t.Fatalf("SetFleetSettingsState = (%v, %v)", ok, err)
		}
	}
	looked(0, coord.FleetSettingState{Is: json.RawMessage("1"), Streams: 48, Done: 47})
	if now := said(); now.Tag != "0" || now.By != "" || !now.At.IsZero() || now.Settings[fleetCopies].Value != nil ||
		string(now.Settings[fleetCopies].Is) != "1" || !now.Settings[fleetCopies].Met {
		t.Errorf("before anybody set anything it says %+v", now)
	}

	if _, err := e.FleetSettings().Change(t.Context(), fleetAsks(`{"stream":{"replicas":3}}`)); err != nil {
		t.Fatal(err)
	}
	set, _, _ := fleet.kept(t)
	now := said()
	if copies := now.Settings[fleetCopies]; now.Tag != strconv.FormatUint(set, 10) || now.By != "ada" || now.At.IsZero() || copies.Value != int64(3) ||
		copies.Met || copies.Done != 0 || copies.Since != nil || !strings.HasPrefix(copies.Waits, "no node has taken this up yet") {
		t.Errorf("a change that nobody has looked at yet is said as %+v", now)
	}
	if age := now.Settings[fleetEventAge]; age.Value != nil || !age.Met || age.Waits != "" {
		t.Errorf("the setting that nobody set is said as %+v", age)
	}

	since := time.Date(2030, 1, 7, 9, 0, 0, 0, time.UTC)
	looked(set, coord.FleetSettingState{Is: json.RawMessage("1"), Streams: 48, Done: 47, Since: since, Waits: "node-c is away"})
	if copies := said().Settings[fleetCopies]; copies.Met || copies.Done != 47 || copies.Waits != "node-c is away" ||
		copies.Since == nil || !copies.Since.Equal(since) {
		t.Errorf("with one stream left it is said as %+v", copies)
	}
	looked(set, coord.FleetSettingState{Is: json.RawMessage("3"), Streams: 48, Done: 48})
	if copies := said().Settings[fleetCopies]; !copies.Met || copies.Since != nil || copies.Waits != "" {
		t.Errorf("once every stream has it it is said as %+v", copies)
	}
}

// A CHANGE IS ONE RECORD, WRITTEN ONCE, WITH WHO ASKED FOR IT. One that is only checked, one that comes to nothing and one made from
// settings that have moved on write nothing; and what a later build keeps in the record stays there.
//
// Mutations: write what was only to be checked, or what changes nothing; take any tag; lose who asked, or the later build's field;
// have null set a value.
func TestAChangeOfTheFleetsSettingsIsOneRecord(t *testing.T) {
	t.Parallel()
	fleet, e := serversOf(t, []string{"node-a", "node-b", "node-c"})
	if _, ok, err := fleet.record.SetFleetSettings(t.Context(), coord.FleetSettings{Settings: json.RawMessage(`{"later":{"has":1}}`),
		By: "bo", ByKind: iam.ActorHuman, At: time.Now().UTC(),
		Extra: map[string]json.RawMessage{"later": json.RawMessage(`"kept"`)}}); err != nil || !ok {
		t.Fatalf("SetFleetSettings = (%v, %v)", ok, err)
	}
	asks := func(c FleetSettingsChange) (moves, tag string) {
		t.Helper()
		out, err := e.FleetSettings().Change(t.Context(), c)
		if err != nil {
			t.Fatalf("%s is refused: %v", c.Patch, err)
		}
		var said []string
		for _, m := range out.Moves {
			said = append(said, m.Path+" "+inJSON(m.Before)+" to "+inJSON(m.After))
		}
		return strings.Join(said, ", "), out.Tag
	}
	three := fleetAsks(`{"stream":{"replicas":3}}`)
	check := three
	check.Check = true
	for _, step := range []struct {
		name       string
		ask        FleetSettingsChange
		moves, tag string
		by, holds  string
	}{
		{"one that is only checked", check, "stream.replicas null to 3", "1", "bo", `{"later":{"has":1}}`},
		{"a change", three, "stream.replicas null to 3", "2", "ada", `{"later":{"has":1},"stream":{"replicas":3}}`},
		{"the same again", three, "", "2", "ada", `{"later":{"has":1},"stream":{"replicas":3}}`},
		{"two at once", fleetAsks(`{"stream":{"replicas":5,"event_retention_hours":12.5}}`),
			"stream.event_retention_hours null to 12.5, stream.replicas 3 to 5", "3", "ada",
			`{"later":{"has":1},"stream":{"event_retention_hours":12.5,"replicas":5}}`},
		{"nobody to set them any more", FleetSettingsChange{Base: "3", By: ada,
			Patch: json.RawMessage(`{"stream":{"replicas":null,"event_retention_hours":null}}`)},
			"stream.event_retention_hours 12.5 to null, stream.replicas 5 to null", "4", "ada", `{"later":{"has":1}}`},
	} {
		moves, tag := asks(step.ask)
		version, by, holds := fleet.kept(t)
		if moves != step.moves || tag != step.tag || inJSON(version) != step.tag || by != step.by || holds != step.holds {
			t.Errorf("%s moves %q to tag %s, and %s's record %d holds %s; want %q to tag %s, and %s's to hold %s",
				step.name, moves, tag, by, version, holds, step.moves, step.tag, step.by, step.holds)
		}
	}
	set, _, err := fleet.record.FleetSettings(t.Context())
	if err != nil || string(set.Extra["later"]) != `"kept"` || set.ByKind != ada.Kind || set.OperatorID != ada.OperatorID || set.At.IsZero() {
		t.Errorf("the record is %+v (%v), want ada's in full and the later build's field in it", set, err)
	}
	stale := three
	stale.Base = "3"
	if _, err := e.FleetSettings().Change(t.Context(), stale); !errors.Is(err, ErrFleetSettingsMoved) {
		t.Errorf("one made from settings that have moved on ends with %v", err)
	}
	if version, _, _ := fleet.kept(t); version != 4 {
		t.Errorf("and the record is at %d, want 4", version)
	}
}

// inJSON is value as JSON.
func inJSON(value any) string {
	text, err := json.Marshal(value)
	if err != nil {
		return err.Error()
	}
	return string(text)
}

// WHAT ISN'T THE FLEET'S TO SET, OR NOT IN THAT SHAPE, IS REFUSED BY WHAT IT IS, and nothing is written.
//
// Mutations: take a node's own setting; take a value out of range; answer one that is no object as if it changed nothing.
func TestAChangeThatTheFleetCannotTakeIsRefused(t *testing.T) {
	t.Parallel()
	fleet, e := serversOf(t, []string{"node-a"})
	for patch, want := range map[string]string{
		`{"api":{"port":9000},"stream":{"replicas":3}}`: "own api.port",
		`{"stream":{"replicas":6}}`:                     "invalid stream.replicas",
		`{"stream":{"replicas":0}}`:                     "invalid stream.replicas",
		`{"stream":{"replica":3}}`:                      "invalid stream.replica",
		`{"stream":3}`:                                  "invalid stream",
		`[]`:                                            "invalid ",
		`null`:                                          "invalid ",
		``:                                              "invalid ",
	} {
		out, err := e.FleetSettings().Change(t.Context(), fleetAsks(patch))
		got := inJSON(out)
		if own, are := errors.AsType[*config.NodeSettingError](err); are {
			got = "own " + strings.Join(own.Paths, " ")
		} else if invalid, are := errors.AsType[*SettingsInvalid](err); are {
			got = "invalid "
			for _, p := range invalid.Problems {
				got += p.Path
			}
		}
		if got != want {
			t.Errorf("%s is refused as %q (%v), want %q", patch, got, err, want)
		}
	}
	if version, _, _ := fleet.kept(t); version != 0 {
		t.Errorf("the record is at %d after them", version)
	}
}

// NO NODE LOSES THE COPIES IT GOES BY: one that acknowledges a write before it is on the disk loses it with fewer, so a change
// to fewer is refused while it runs, whoever asks. One that is gone keeps nobody from it, and one that hasn't said is named
// beforehand rather than taken for one that needs none.
//
// Mutations: lower them below what a node goes by; hold a dead node's word against the change, or refuse one that leaves
// enough; pass a silent node over.
func TestNoNodeLosesTheCopiesItGoesBy(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fleet, e := serversOf(t, []string{"node-a", "node-b", "node-c"})
	fleet.restsOn(t, "node-b", 3)
	fleet.restsOn(t, "node-c", 3)
	change := func(patch string) (FleetSettingsChanged, error) {
		return e.FleetSettings().Change(ctx, fleetAsks(patch))
	}
	out, err := change(`{"stream":{"replicas":1}}`)
	rests, are := errors.AsType[*CopiesRestedOn](err)
	if !are || !slices.Equal(rests.Nodes, []string{"node-b", "node-c"}) || rests.Copies != 3 {
		t.Fatalf("one copy, where two nodes go by three, ends with (%+v, %v)", out, err)
	}
	if version, _, _ := fleet.kept(t); version != 0 {
		t.Errorf("refused, it leaves the record at %d", version)
	}
	for _, copies := range []string{"3", "5"} {
		if _, err := change(`{"stream":{"replicas":` + copies + `}}`); err != nil {
			t.Errorf("%s copies are refused: %v", copies, err)
		}
	}

	// node-b restarts, and hasn't said yet; node-c is gone, though what it said is still there.
	held, err := fleet.leases.ListLive(ctx, coord.ClassNode)
	if err != nil {
		t.Fatal(err)
	}
	for _, lease := range held {
		if node, _ := coord.NodeID(lease.Resource); node != e.id {
			if ok, err := fleet.leases.Release(ctx, lease.Resource, lease.Owner, lease.Epoch); err != nil || !ok {
				t.Fatalf("Release(%s) = (%v, %v)", node, ok, err)
			}
		}
	}
	fleet.present(t, member("node-b", placement.RoleData))
	out, err = change(`{"stream":{"replicas":1}}`)
	if said := warned(out.Warnings); err != nil || !strings.Contains(said, `"node-b" hasn't said`) || strings.Contains(said, "node-c") {
		t.Errorf("with nobody left who is known to go by them it ends with %v and warns %q", err, said)
	}
}

// WHAT A CHANGE BRINGS IS SAID BEFOREHAND, AND KEEPS NOBODY FROM IT: that every stream stays as it is until there are as many servers
// as it is to have copies, which one that is away counts among, which streams have no room for them, taken one after another as they
// will be made, and that events too old for a shorter age go at once. That goes by the stream that keeps them longest, and one that
// can't be read is taken for one that has something to lose. A broker that is somebody else's, and a group that nobody could read,
// say nothing of how many servers there are.
//
// Mutations: refuse copies that no server is there for; count a server that is away for none; judge the room for each stream as if it were
// the only one, or for one that has its copies; go by the shortest age that a stream has, or by the ones that could be read; warn of a longer
// age, or of one that is no longer set; name the events of a stream that keeps none; leave out what a server would refuse, or name a
// stream for it that keeps what it is asked to, or keeps no events.
func TestWhatAFleetsChangeBringsIsSaidBeforehand(t *testing.T) {
	t.Parallel()
	const (
		old   = " are deleted at once, and nothing brings them back."
		copy3 = `{"stream":{"replicas":3}}`
	)
	three, unread := []string{"node-a", "node-b", "node-c"}, errors.New("no leader")
	holds := func(name string, bytes uint64, on ...string) jetstream.FleetStream {
		s := jetstream.FleetStream{Name: name, Copies: len(on), Sure: len(on), Bytes: bytes << 30}
		for _, server := range on {
			s.On = append(s.On, raftpeer.IDOf(server))
		}
		return s
	}
	events := func(ages ...time.Duration) (out []jetstream.FleetStream) {
		for i, age := range ages {
			out = append(out, jetstream.FleetStream{Name: fmt.Sprint("E", i), Copies: 1, Sure: 1, Events: true, Age: age * time.Hour})
		}
		return append(out, jetstream.FleetStream{Name: "OTHER", Copies: 1, Sure: 1})
	}
	small := []shortcopy.Member{{Node: "node-b", Limit: 10 << 30}, {Node: "node-c", Limit: -1}, {Node: "node-a", Limit: -1}}
	copied := func(whole bool) (out []shortcopy.Member) {
		for _, node := range three {
			out = append(out, shortcopy.Member{Node: node, Limit: 1, Copies: map[string]shortcopy.Copy{"A": {Whole: whole}}})
		}
		return out
	}
	for name, tc := range map[string]struct {
		nodes    []string
		offline  []string
		streams  []jetstream.FleetStream
		unlisted error
		stores   []shortcopy.Member
		here     []shortcopy.Member // what node-a says instead
		unsaid   error
		patch    string
		want     string
		deletes  string
	}{
		"a lone server": {nodes: three[:1], patch: copy3,
			want: "stream.replicas: the broker has 1 server, and a stream gets all of its copies or none, each on a server of its own: " +
				"every stream stays as it is until there are 3"},
		"one of three away": {nodes: three, offline: three[2:], patch: copy3, stores: small[:1],
			want: "stream.replicas: the broker has 3 servers, 2 of them running: one that is away gets its copies once it is back"},
		"as many as there are": {nodes: three, patch: copy3, stores: small, streams: []jetstream.FleetStream{holds("A", 9, "node-a")}},
		"no room for the second": {nodes: three, patch: copy3, stores: small,
			streams: []jetstream.FleetStream{holds("A", 6, "node-a"), holds("B", 5, "node-a")},
			want: `stream.replicas: "A" can't keep 3 copies yet: node-b may store 10.0 GiB, and one more copy would leave less than a tenth of ` +
				"that free: give it a larger volume, or more `stream.store_max_bytes` where that is set, and restart it"},
		"no room beside a copy that is still to come": {nodes: three, patch: copy3, stores: small,
			streams: []jetstream.FleetStream{holds("A", 6, three...), holds("B", 5, "node-a")},
			want: `stream.replicas: "B" can't keep 3 copies yet: node-b may store 10.0 GiB, and one more copy would leave less than a tenth of ` +
				"that free: give it a larger volume, or more `stream.store_max_bytes` where that is set, and restart it"},
		"servers that don't say": {nodes: three, offline: three[1:], patch: copy3, unsaid: errStoreDown,
			streams: []jetstream.FleetStream{holds("A", 1, "node-a")},
			want: "stream.replicas: the broker has 3 servers, 1 of them running: one that is away gets its copies once it is back\n" +
				"stream.replicas: the broker's servers don't say what they hold: node-a: " + errStoreDown.Error()},
		"fewer copies": {nodes: three, patch: `{"stream":{"replicas":1}}`, here: copied(false), stores: copied(true),
			streams: []jetstream.FleetStream{holds("A", 60, "node-a", "node-c")}},
		"fewer copies, and one may be the last whole one": {nodes: three, patch: `{"stream":{"replicas":1}}`, stores: copied(false),
			streams: []jetstream.FleetStream{holds("A", 60, "node-a", "node-c"), holds("B", 60, "node-c")},
			want:    `stream.replicas: "A" can't keep 1 copy yet: node-a's copy isn't known to hold all that the others do, and could be the one that stays (if that goes on, let the work pause for a minute)`},
		"a shorter age": {nodes: three[:1], streams: events(72), patch: `{"stream":{"event_retention_hours":1}}`,
			deletes: "Events and dead letters older than 1 hour" + old},
		"an age that one of them keeps already": {nodes: three[:1], streams: events(24, 72), patch: `{"stream":{"event_retention_hours":48}}`,
			deletes: "Events and dead letters older than 48 hours" + old},
		"an age for what is kept for good": {nodes: three[:1], streams: events(0), patch: `{"stream":{"event_retention_hours":48}}`,
			deletes: "Events and dead letters older than 48 hours" + old},
		"a longer age":           {nodes: three[:1], streams: events(24, 72), patch: `{"stream":{"event_retention_hours":96}}`},
		"the age that they have": {nodes: three[:1], streams: events(72), patch: `{"stream":{"event_retention_hours":72}}`},
		"an age, and one can't be read": {nodes: three[:1], patch: `{"stream":{"event_retention_hours":0.7}}`,
			streams: []jetstream.FleetStream{{Name: "E", Events: true, Unread: unread}},
			deletes: "Events and dead letters older than 0.7 hours" + old},
		"copies, and nobody lists the streams": {nodes: three, unlisted: unread, patch: copy3, stores: small,
			want: "stream.replicas: the broker's servers don't say what they hold: no leader"},
		"an age, and nobody lists them": {nodes: three[:1], unlisted: unread, patch: `{"stream":{"event_retention_hours":0.7}}`,
			want:    "stream.event_retention_hours: the broker's servers don't say what they hold: no leader",
			deletes: "Events and dead letters older than 0.7 hours" + old},
		"an age that a server would refuse": {nodes: three, patch: `{"stream":{"event_retention_hours":96}}`,
			stores: []shortcopy.Member{{Node: "node-a", Limit: 1 << 30, Reserved: 2 << 30, Copies: map[string]shortcopy.Copy{"E0": {}, "E1": {}, "OTHER": {}}},
				{Node: "node-b", Limit: -1}, {Node: "node-c", Limit: -1}}, streams: events(96, 24),
			want: `stream.event_retention_hours: "E1" can't keep 96 hours of events yet: node-a may store 1.0 GiB, less than the 2.0 GiB that ` +
				"its streams may take together: give it a larger volume, or more `stream.store_max_bytes` where that is set, and restart it"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet, e := serversOf(t, tc.nodes, tc.offline...)
			seen := e.backends.broker.(*fakeMember)
			seen.stores, seen.storesOK = tc.stores, tc.unsaid
			if tc.here != nil {
				e.backends.broker = &fakeMember{group: seen.group, stores: tc.here}
			}
			e.backends.Queue = &listedQueue{EventQueue: e.backends.Queue, streams: tc.streams, err: tc.unlisted}
			for _, only := range []bool{true, false} {
				ask := fleetAsks(tc.patch)
				ask.Check = only
				out, err := e.FleetSettings().Change(t.Context(), ask)
				if said := warned(out.Warnings); err != nil || said != tc.want || out.Deletes != tc.deletes || len(out.Moves) != 1 {
					t.Errorf("only checked %v, it ends with %v, moves %d, deletes %q and warns %q, want %q and %q", only, err, len(out.Moves),
						out.Deletes, said, tc.deletes, tc.want)
				}
			}
			if version, by, _ := fleet.kept(t); version == 0 || by != ada.Name {
				t.Errorf("the record is at %d, by %q, want the change in it", version, by)
			}
			out, err := e.FleetSettings().Change(t.Context(), fleetAsks(`{"stream":{"replicas":null,"event_retention_hours":null}}`))
			if err != nil || len(out.Moves) != 1 || len(out.Warnings) > 0 || out.Deletes != "" {
				t.Errorf("having nobody set it any more ends with (%+v, %v)", out, err)
			}
		})
	}

	pair := newBrokerFleet(t)
	asked := pair.node(t, member("node-a", placement.RoleData), &fakeMember{groupOK: errStoreDown})
	pair.restsOn(t, "node-a", 0)
	elsewhere := newBrokerFleet(t)
	client := elsewhere.node(t, placement.NodeProfile{ID: "node-a", Roles: placement.Roles(placement.RoleData),
		Broker: placement.BrokerClient}, nil)
	elsewhere.restsOn(t, "node-a", 0)
	for name, tc := range map[string]struct {
		e    *Engine
		want string
	}{
		"a group that nobody could read": {asked, "stream.replicas: the broker's servers don't say what they hold: node-a: " + errStoreDown.Error()},
		"somebody else's broker":         {client, ""},
	} {
		tc.e.backends.Queue = &listedQueue{EventQueue: tc.e.backends.Queue, streams: []jetstream.FleetStream{holds("A", 9, "node-a")}}
		if out, err := tc.e.FleetSettings().Change(t.Context(), fleetAsks(`{"stream":{"replicas":5}}`)); err != nil || warned(out.Warnings) != tc.want {
			t.Errorf("with %s it ends with %v and warns %q, want %q", name, err, warned(out.Warnings), tc.want)
		}
	}
}

// listedQueue is a node's queue over the streams that a case lists.
type listedQueue struct {
	queue.EventQueue
	streamSettings
	streams []jetstream.FleetStream
	err     error
}

func (q *listedQueue) FleetStreams(context.Context) ([]jetstream.FleetStream, error) {
	return q.streams, q.err
}

// settingsStore is a fleet's store that fails as a case says.
type settingsStore struct {
	*memoryFleet
	unread, stateUnread, statusUnread, lost, unanswered bool

	// asked is what happens as the nodes' word is read, nil for nothing.
	asked func()
}

func (s *settingsStore) FleetSettings(ctx context.Context) (coord.FleetSettings, bool, error) {
	if s.unread {
		return coord.FleetSettings{}, false, errStoreDown
	}
	return s.memoryFleet.FleetSettings(ctx)
}

func (s *settingsStore) FleetSettingsState(ctx context.Context) (coord.FleetSettingsState, bool, error) {
	if s.stateUnread {
		return coord.FleetSettingsState{}, false, errStoreDown
	}
	return s.memoryFleet.FleetSettingsState(ctx)
}

func (s *settingsStore) NodeStatusRecords(ctx context.Context, read coord.NodeStatusRead) ([]coord.NodeStatusRecord, error) {
	if s.asked != nil {
		s.asked()
	}
	if s.statusUnread {
		return nil, errStoreDown
	}
	return s.memoryFleet.NodeStatusRecords(ctx, read)
}

func (s *settingsStore) SetFleetSettings(ctx context.Context, set coord.FleetSettings) (coord.FleetSettings, bool, error) {
	if s.lost {
		return coord.FleetSettings{}, false, nil
	}
	if s.unanswered {
		return coord.FleetSettings{}, false, errStoreDown
	}
	return s.memoryFleet.SetFleetSettings(ctx, set)
}

// looked is a fleet in which something happens as somebody looks up where the files are.
type looked struct {
	sharedFleet
	as func()
}

func (l looked) ObjectBackends(ctx context.Context) (coord.ObjectBackends, bool, error) {
	defer l.as()
	return l.sharedFleet.ObjectBackends(ctx)
}

// WHAT THE WHOLE FLEET HAS IS CHANGED ONLY FOR WHOEVER IS STILL SIGNED IN once its nodes have had their say, which takes seconds
// where they try another bucket. For anybody else neither a setting nor where the files are is written, and that they were
// signed out and that nobody can tell are two things. The CONTROL is one who stays.
//
// Mutations: ask nothing before the settings are written, or before a store is given up; take what nobody can tell for signed
// out; ask in the time of a request whose sender has left.
func TestTheFleetIsChangedOnlyForWhoeverIsStillSignedIn(t *testing.T) {
	t.Parallel()
	boot, acme := testBootstrap(t), bucketNamed("acme")
	for name, made := range map[string]func(meanwhile func()) (change func(context.Context) error, changed func() bool){
		"a setting": func(meanwhile func()) (func(context.Context) error, func() bool) {
			fleet, e := serversOf(t, []string{"node-a"})
			e.backends.Fleet = &settingsStore{memoryFleet: fleet.record, asked: meanwhile}
			return func(ctx context.Context) error {
				_, err := e.FleetSettings().Change(ctx, fleetAsks(`{"stream":{"replicas":1}}`))
				return err
			}, func() bool { version, _, _ := fleet.kept(t); return version != 0 }
		},
		"a store given up": func(meanwhile func()) (func(context.Context) error, func() bool) {
			f := newFilesFleet(&boot, onBroker, acme)
			recordFiles(t, f.records, inStores(t, onBroker, acme))
			e := f.engine(t, "node-a", nil)
			e.backends.Fleet = looked{f.records, meanwhile}
			return func(ctx context.Context) error {
				_, err := e.FleetSettings().GiveUp(ctx, acme.Identity(), false)
				return err
			}, func() bool { at, _ := f.at(t); return at.Also[0].GivenUp }
		},
	} {
		for state, now := range map[string]struct {
			is          func(*authtest.Person)
			out, unsure bool
		}{
			"signed out":      {is: (*authtest.Person).SignOut, out: true},
			"nobody can tell": {is: (*authtest.Person).LoseSight, unsure: true},
			"still signed in": {is: func(*authtest.Person) {}},
			"not waiting":     {}, // their client has left, which ends no change
		} {
			person := authtest.SignIn(t)
			sent, leave := context.WithCancel(t.Context())
			change, changed := made(func() {
				if now.is == nil {
					leave()
				} else {
					now.is(person)
				}
			})
			err := errors.New("nobody was let in")
			person.Through(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				err = change(context.WithoutCancel(r.Context()))
			})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(sent, http.MethodPost, "/fleet/settings", nil))
			leave()
			ended, is := errors.AsType[*auth.Ended](err)
			if (err != nil) != (now.out || now.unsure) || is != (err != nil) || is && (ended.Refusal != nil) != now.out || changed() != (err == nil) {
				t.Errorf("%s, %s by then: it ends with %v, and changed = %t", name, state, err, changed())
			}
		}
	}
}

// WHAT COULDN'T BE READ, WHAT SOMEBODY ELSE CHANGED MEANWHILE AND WHAT NOBODY ANSWERED ARE THREE THINGS: the first two
// changed nothing, and the last one may have. Nothing is taken for what it isn't because nobody could tell.
//
// Mutations: answer any of them as another, or as a change that was made; judge a change by a node's word that couldn't be read.
func TestWhatBecameOfAFleetsChangeIsSaidAsItIs(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		store settingsStore
		want  error
	}{
		"what is set, unread":                                     {settingsStore{unread: true}, ErrFleetSettingsUnread},
		"what the nodes say, unread":                              {settingsStore{statusUnread: true}, ErrFleetSettingsUnread},
		"somebody else was first, and how far they are is unread": {settingsStore{lost: true, stateUnread: true}, ErrFleetSettingsMoved},
		"a write nobody answered":                                 {settingsStore{unanswered: true}, ErrFleetSettingsUnanswered},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet, e := serversOf(t, []string{"node-a"})
			tc.store.memoryFleet = fleet.record
			e.backends.Fleet = &tc.store
			out, err := e.FleetSettings().Change(t.Context(), fleetAsks(`{"stream":{"replicas":1}}`))
			for _, other := range []error{ErrFleetSettingsUnread, ErrFleetSettingsMoved, ErrFleetSettingsUnanswered} {
				if errors.Is(err, other) != errors.Is(other, tc.want) {
					t.Errorf("it ends with (%+v, %v), want %v alone", out, err, tc.want)
				}
			}
			if version, _, _ := fleet.kept(t); version != 0 {
				t.Errorf("the record is at %d", version)
			}
			_, err = e.FleetSettings().Said(t.Context())
			if unread := tc.store.unread || tc.store.stateUnread; errors.Is(err, ErrFleetSettingsUnread) != unread {
				t.Errorf("reading them ends with %v", err)
			}
		})
	}
}
