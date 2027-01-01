package jetstreamtest

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/shortcopy"
)

// awaitStreams waits until the fleet's streams, as q reads them, are as done says, and returns them.
func awaitStreams(t *testing.T, q *js.Queue, what string, done func([]js.FleetStream) bool) []js.FleetStream {
	t.Helper()
	deadline := time.After(time.Minute)            //fixedwait:liveness
	again := time.NewTicker(time.Millisecond * 50) //fixedwait:liveness
	defer again.Stop()
	for {
		all, err := q.FleetStreams(t.Context())
		if err == nil && done(all) {
			return all
		}
		select {
		case <-again.C:
		case <-deadline:
			t.Fatalf("a minute on, %s: %+v, %v", what, all, err)
		}
	}
}

// A LOOK AT THE STREAMS ENDS IN ITS TIME HOWEVER MANY NOBODY LEADS, and names each of those beside what the others' leaders say: one server of
// three is down, and with it the only copy of some and the leader of others, whose second copy alone can elect none. Of the former the group's leader
// says so at once, and of the latter nobody says anything.
//
// Mutations: give each look at one a time of its own, one after another; end with an error at the first that nobody leads; leave those out; tell
// of the two alike.
func TestALookEndsWithStreamsThatNobodyLeads(t *testing.T) {
	c := StartCluster(t, 3, js.Config{SyncAlways: true, Replicas: 1})
	left, others := metaLeader(t, c)
	q := c.Client(t, left)
	_, api := memberAPI(t, c, left)
	const made = 16 // beside those that a client makes, so that each server has several of either kind
	for i := range made {
		name := fmt.Sprintf("CREWLET_LOOK_%d", i)
		//metaterm:bound a test's own stream, by the case's context
		if _, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: name, Subjects: []string{name}, Replicas: 1 + i%2}); err != nil {
			t.Fatal(err)
		}
	}
	streams := awaitStreams(t, q, "every stream has a leader", func(all []js.FleetStream) bool {
		return len(all) > made && !slices.ContainsFunc(all, func(s js.FleetStream) bool { return s.Unread != nil })
	})
	const unled, away = "no server that leads it answered within 5 seconds", "no server that has a copy of it runs"
	var gone map[string]string // why each can't be read
	stops := slices.IndexFunc(others, func(i int) bool {
		gone = map[string]string{}
		kinds := map[string]bool{}
		for _, s := range streams {
			if s.On[0] == raftpeer.IDOf(c.Configs[i].ServerName) { // Its leader, which comes first.
				if gone[s.Name] = unled; len(s.On) == 1 {
					gone[s.Name] = away
				}
				kinds[gone[s.Name]] = true
			}
		}
		return len(kinds) == 2
	})
	if stops < 0 {
		t.Fatalf("premise: neither of the others leads a stream of either kind: %+v", streams)
	}
	c.StopMember(others[stops])
	within, done := context.WithTimeout(t.Context(), js.FleetLook)
	defer done()
	all, err := q.FleetStreams(within)
	if err != nil || len(all) != len(streams) {
		t.Fatalf("with %v led by nobody, a look has %d streams: %v", gone, len(all), err)
	}
	for _, s := range all {
		why := gone[s.Name]
		if why == "" && s.Unread != nil && s.Unread.Error() == unled {
			continue // Its leader stays, and has lost the other copy: it goes on for some seconds, or has given up already.
		}
		if (why != "") != (s.Unread != nil) || why != "" && s.Unread.Error() != why {
			t.Errorf("%s is read as %v, want %q", s.Name, s.Unread, why)
		}
	}
}

// countsFor has the stream called name count for so many copies, which all hold everything: one that is written to lacks
// something for a moment whenever a record is on its way to it.
func countsFor(t *testing.T, q *js.Queue, name string, copies int) {
	t.Helper()
	deadline := time.After(time.Minute)            //fixedwait:liveness
	again := time.NewTicker(time.Millisecond * 50) //fixedwait:liveness
	defer again.Stop()
	for {
		err := q.SetStreamSure(t.Context(), name, copies, false)
		if err == nil {
			return
		}
		if !errors.Is(err, js.ErrNotFull) {
			t.Fatal(err)
		}
		select {
		case <-again.C:
		case <-deadline:
			t.Fatalf("a minute on, %s doesn't count for %d copies: %v", name, copies, err)
		}
	}
}

// A STREAM IS KEPT IN AS MANY COPIES AS ASKED WHILE IT IS WRITTEN TO, more of them and fewer, a coordination bucket as a log:
// what was acknowledged is all there, and nothing else that the stream has changes. The copies that it had are the ones it counts
// for until each new one was seen to hold everything, for a member that starts then as well, and every member hears from each other
// what it has of them and what else it may store. A number that the broker has too few members for is refused, in a way the caller can
// tell, and changes nothing.
//
// Mutations: write the stream's configuration without its metadata; count the new copies as soon as they are asked for, or
// without the leader's word; leave the mark once they are all there; take a refusal for a success; have a member say what it holds
// and not what it may, or not what it has promised; vouch for no copy that is being written to.
func TestAStreamsCopiesChangeWhileItIsWritten(t *testing.T) {
	t.Parallel()
	c := StartCluster(t, 3, js.Config{})
	q := c.Client(t, 0)
	_, api := memberAPI(t, c, 1)
	const log, bucket = "CREWLET_PROBE_LOG", "KV_crewlet_probe"
	if _, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: log, Subjects: []string{"crewlet.probe.log.>"},
		MaxBytes: 64 << 20, MaxAge: 48 * time.Hour, Duplicates: time.Minute, Discard: jetstream.DiscardNew, AllowDirect: true,
		Metadata: map[string]string{"crewlet.said": "by somebody"}}); err != nil {
		t.Fatalf("make a log: %v", err)
	}
	if _, err := api.CreateKeyValue(t.Context(), jetstream.KeyValueConfig{Bucket: "crewlet_probe", MaxBytes: 8 << 20,
		LimitMarkerTTL: time.Minute}); err != nil {
		t.Fatalf("make a bucket: %v", err)
	}
	read := func(name string) *jetstream.StreamInfo {
		t.Helper()
		info, err := jsapi.LookupStream(t.Context(), api, name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		return info
	}
	before := map[string]jetstream.StreamConfig{log: read(log).Config, bucket: read(bucket).Config}

	writing, stop := context.WithCancel(t.Context())
	var writer sync.WaitGroup
	defer writer.Wait() // Before its connection is closed.
	defer stop()
	var acknowledged uint64
	writer.Go(func() {
		for body := make([]byte, 2<<10); writing.Err() == nil; acknowledged++ {
			if _, err := api.Publish(context.WithoutCancel(writing), "crewlet.probe.log.a", body); err != nil {
				t.Errorf("a write is refused while the copies change: %v", err)
				return
			}
		}
	})
	for _, copies := range []int{3, 1} {
		for name := range before {
			if err := q.SetStreamCopies(t.Context(), name, copies, false); err != nil {
				t.Fatal(err)
			}
		}
		for _, s := range awaitStreams(t, q, fmt.Sprintf("the streams aren't kept in %d copies", copies), func(all []js.FleetStream) bool {
			there := 0
			for _, s := range all {
				if _, ours := before[s.Name]; ours && s.Copies == copies && s.Full == copies && !s.Moving &&
					len(s.Behind)+len(s.Away) == 0 {
					there++
				}
			}
			return there == len(before)
		}) {
			if _, ours := before[s.Name]; ours && s.Sure != 1 {
				t.Errorf("%s counts for %d copies before anybody has said so, want the one that it had", s.Name, s.Sure)
			}
		}
		for name := range before {
			if err := q.SetStreamSure(t.Context(), name, copies+1, false); !errors.Is(err, js.ErrNotFull) {
				t.Errorf("%s is to count for a copy more than there is: %v", name, err)
			}
			for i, member := range c.Servers {
				if held, err := member.HeldCopies(); err != nil || held[name] > 1 {
					t.Errorf("member %d counts %d copies of %s before anybody has said so (%v)", i, held[name], name, err)
				}
			}
			countsFor(t, q, name, copies)
			if is := read(name).Config; jsprovision.Whole(is.Replicas, is.Metadata) != copies {
				t.Errorf("%s has %v once %d copies of it were seen", name, is.Metadata, copies)
			}
		}
		for i, member := range c.Servers {
			if copies < len(c.Servers) {
				break // One that is given up may still be there for a moment.
			}
			var stores []shortcopy.Member
			eventually(t, time.Minute, "every copy of a stream in use known to be whole", func() bool {
				var err error
				if stores, err = member.Stores(t.Context()); err != nil || len(stores) != copies {
					t.Fatalf("member %d hears of %+v (%v), want every member", i, stores, err)
				}
				return !slices.ContainsFunc(stores, func(s shortcopy.Member) bool { return !s.Copies[log].Whole || !s.Copies[bucket].Whole })
			})
			for _, s := range stores {
				if of := s.Copies[log]; s.Off || s.Limit != c.Configs[i].StoreMaxBytes || s.Stored == 0 || s.Reserved < 64<<20 ||
					of.Stopped || of.Last == 0 || of.Bytes == 0 {
					t.Errorf("member %d hears of a store like %+v", i, s)
				}
			}
		}
	}
	stop()
	writer.Wait()
	if state := read(log).State; acknowledged == 0 || state.Msgs < acknowledged || state.NumDeleted != 0 {
		t.Errorf("of %d acknowledged writes the log holds %d, with %d gone", acknowledged, state.Msgs, state.NumDeleted)
	}
	if err := q.SetStreamCopies(t.Context(), log, 5, false); !jsprovision.Unplaceable(err) {
		t.Errorf("five copies on three members: %v, want it refused for want of members", err)
	}
	for name, was := range before {
		if is := read(name).Config; !reflect.DeepEqual(is, was) {
			t.Errorf("%s came to have %+v, want %+v", name, is, was)
		}
	}
}

// A MEMBER THAT IS AWAY HOLDS NOTHING UP. A stream whose only copy it has is named with why it can't be read, every other one
// is read, and those with a copy there say whose is missing. More copies asked for meanwhile are made: the broker is done once
// the others have theirs, and that member gets its own once it is back. What is asked for as the member goes that leads the
// cluster's metadata, with which a request that is out goes too, the next one does.
//
// Mutations: fail the look for the one stream; leave out what can't be read; take a copy that isn't running for one behind,
// or for one that holds everything; ask for a change once.
func TestAMemberThatIsAwayHoldsNoStreamUp(t *testing.T) {
	t.Parallel()
	c := StartCluster(t, 3, js.Config{Replicas: 3})
	leads := leaderOf(t, c)
	away := (leads + 1) % 3
	member := c.Configs[away].ServerName
	// A leader gives no copy to a member that it never heard from. This one has given each a copy of the queue's own streams.
	q := c.Client(t, leads)
	_, api := memberAPI(t, c, leads)
	only := map[string][]string{} // The streams whose one copy each member has: the broker puts each where it chooses.
	for i := 0; len(only) < 3; i++ {
		made, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: fmt.Sprintf("CREWLET_PROBE_%d", i),
			Subjects: []string{fmt.Sprintf("crewlet.probe.%d", i)}, MaxBytes: 1 << 20})
		if err != nil {
			t.Fatalf("make a stream of one copy: %v", err)
		}
		on := made.CachedInfo().Cluster.Leader
		only[on] = append(only[on], made.CachedInfo().Config.Name)
	}
	lost, grown := only[member], only[c.Configs[leads].ServerName][0]
	c.StopMember(away)

	if err := q.SetStreamCopies(t.Context(), grown, 3, false); err != nil {
		t.Fatalf("three copies asked for with a member away: %v", err)
	}
	for _, s := range awaitStreams(t, q, "the member that is away isn't told of", func(all []js.FleetStream) bool {
		told := 0
		return !slices.ContainsFunc(all, func(s js.FleetStream) bool {
			if slices.Contains(lost, s.Name) {
				told++
				return s.Unread == nil
			}
			return s.Unread != nil || s.Copies == 3 && (s.Moving || s.Full != 2 || !slices.Equal(s.Away, []string{member}))
		}) && told == len(lost)
	}) {
		if s.Name == grown && s.Copies != 3 || s.Unread == nil && s.Copies == 1 && (s.Has != 1 || len(s.Away) != 0) {
			t.Errorf("with a member away, a stream is told as %+v", s)
		}
	}
	c.RestartMember(t, away)
	awaitStreams(t, q, "the copies aren't all there with the member back", func(all []js.FleetStream) bool {
		return !slices.ContainsFunc(all, func(s js.FleetStream) bool {
			return s.Unread != nil || s.Moving || s.Full != s.Copies || len(s.Behind)+len(s.Away) > 0
		})
	})

	leads = leaderOf(t, c)
	var stays string // One whose only copy another member has, which needs no leader of its own chosen.
	for i, cfg := range c.Configs {
		if name := only[cfg.ServerName][0]; i != leads && name != grown {
			stays, q = name, c.Client(t, i)
		}
	}
	c.StopMember(leads)
	if err := q.SetStreamAge(t.Context(), stays, time.Hour, false); err != nil {
		t.Errorf("another age asked for as the metadata's leader goes: %v", err)
	}
}
