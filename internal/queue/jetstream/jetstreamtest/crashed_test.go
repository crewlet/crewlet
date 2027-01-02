package jetstreamtest

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/shortcopy"
)

// A MEMBER THAT CRASHED IS WAITED FOR UNTIL ITS COPY HAS STAYED WHOLE, half a minute after it was first
// seen so, and says of itself how long it has been up. One that stopped cleanly is taken for whole at
// once. And one that crashed and lost a block is never taken for whole, asked from its first answer on, also
// after a clean stop right after it came back.
//
// NOT PARALLEL, as TestAMemberWhoseCopyIsShortGivesUpTheLead.
//
// Mutation: have the server not say how the run before ended, or always say that it ended cleanly; believe the
// first look; or have any clean stop end a crash.
func TestAMemberThatCrashedIsWaitedForUntilItsCopyStaysWhole(t *testing.T) {
	const bucket, stream, back = "crashed_claims", "KV_crashed_claims", 1
	c := StartCluster(t, 3, js.Config{SyncAlways: true})
	_, api := memberAPI(t, c, 0)
	bucketOfClaims(t, api, bucket, 50)
	asks, name, dir := c.Client(t, 0), c.Configs[back].ServerName, c.Configs[back].StoreDir
	// asked asks until done, of each answer in which the member had a part.
	asked := func(what string, done func(shortcopy.Others) bool) {
		t.Helper()
		eventually(t, 2*time.Minute, what, func() bool {
			got, err := asks.OthersLack(t.Context())
			_, heard := got.Heard[raftpeer.IDOf(name)]
			return err == nil && heard && done(got)
		})
	}
	crashes := func() { // A crash leaves no list of what the member held.
		t.Helper()
		forgetsItsStop(t, dir)
		c.restartServer(t, back)
	}

	c.StopMember(back)
	c.restartServer(t, back)
	asked("a member that stopped cleanly to be whole", func(got shortcopy.Others) bool {
		if len(got.Settling) > 0 {
			t.Fatalf("%+v is waited for after a clean stop", got.Settling)
		}
		return len(got.Uncompared) == 0
	})

	c.StopMember(back)
	crashes()
	up := time.Duration(0)
	asked("a member that crashed to be whole", func(got shortcopy.Others) bool {
		if len(got.Settling) > 0 {
			up = got.Settling[0].Up
		}
		return len(got.Settling)+len(got.Uncompared)+len(got.Lacking) == 0
	})
	if up < 25*time.Second { // An asking may take three.
		t.Errorf("a member that crashed is whole after it was up for %v", up)
	}

	stopEmptied(t, c, api, back, stream)
	brokertest.LoseBlock(t, dir, stream, 1)
	crashes()
	c.StopMember(back)
	c.restartServer(t, back)
	asked("the copy that lost a block to be found short", func(got shortcopy.Others) bool {
		lacks := slices.Contains(got.Lacking[stream], name)
		if !lacks && !slices.ContainsFunc(got.Settling, func(s shortcopy.Settling) bool { return s.Member == name }) {
			t.Fatalf("a copy that lost a block is taken for whole: %+v", got)
		}
		return lacks
	})
}

// usedMail is a mailbox of three copies with letters that wait for their reader, in blocks of their own, and others that come and
// are read all the time. lost is one of those blocks between others, so a copy that lost it begins and ends as a whole one.
type usedMail struct {
	c             *Cluster
	stream        string
	waiting, lost int
	heavy, still  atomic.Bool // Whether as many letters come as the members take, and whether none does.
}

func mailInUse(t *testing.T, cfg js.Config) *usedMail {
	t.Helper()
	m := &usedMail{c: StartCluster(t, 3, cfg), stream: "MAIL", waiting: 40, lost: 2}
	_, api := memberAPI(t, m.c, 0)
	made, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: m.stream, Subjects: []string{m.stream + ".>"}, Replicas: 3, Retention: jetstream.WorkQueuePolicy})
	if err != nil {
		t.Fatal(err)
	}
	readers := map[string]jetstream.Consumer{}
	for _, name := range []string{"waits", "busy"} {
		if readers[name], err = made.CreateConsumer(t.Context(), jetstream.ConsumerConfig{Durable: name, FilterSubject: m.stream + "." + name, AckPolicy: jetstream.AckExplicitPolicy, Replicas: 3}); err != nil {
			t.Fatal(err)
		}
	}
	for range m.waiting { // Two blocks that nobody reads.
		if _, err := api.Publish(t.Context(), m.stream+".waits", make([]byte, 500_000), jetstream.WithRetryAttempts(50)); err != nil {
			t.Fatal(err)
		}
	}
	using, stop := context.WithCancel(t.Context())
	var uses sync.WaitGroup
	t.Cleanup(func() {
		stop()
		uses.Wait()
	})
	for range 4 {
		uses.Go(func() {
			for using.Err() == nil {
				got, err := readers["busy"].Fetch(16, jetstream.FetchMaxWait(time.Second))
				if err != nil {
					continue // A member is on its way down or up.
				}
				for m := range got.Messages() {
					_ = m.Ack()
				}
			}
		})
	}
	// The whole copy is looked at while some twenty letters a second come, for the more there are the seldomer two
	// members rest at the same entry: how long the proof takes under more of them is not shown here. The short one is
	// looked at while as many come as the members take.
	for range 8 {
		uses.Go(func() {
			next := time.NewTicker(400 * time.Millisecond) //fixedwait:simulated the time between two letters of one writer
			defer next.Stop()
			for using.Err() == nil {
				if !m.still.Load() {
					_, _ = api.Publish(using, m.stream+".busy", make([]byte, 100))
					if m.heavy.Load() {
						continue
					}
				}
				select {
				case <-next.C:
				case <-using.Done():
				}
			}
		})
	}
	return m
}

// held is which members have the block that one lost: a member that starts beside a leader without it drops its own.
func (m *usedMail) held(t *testing.T) string {
	var out []string
	for i, cfg := range m.c.Configs {
		out = append(out, fmt.Sprintf("%s has the block: %v, leads: %v", cfg.ServerName, brokertest.KeepsBlock(t, cfg.StoreDir, m.stream, m.lost), m.c.Servers[i].LeadsStream(m.stream)))
	}
	return strings.Join(out, "; ")
}

// allWhole is whether the members together call each one's copy whole, and none short.
func (m *usedMail) allWhole(t *testing.T) bool {
	t.Helper()
	whole := map[string]bool{}
	for _, srv := range m.c.Servers {
		stores, err := srv.Stores(t.Context())
		if err != nil {
			return false
		}
		for _, is := range stores {
			switch copied := is.Copies[m.stream]; {
			case copied.Short:
				return false
			case copied.Whole:
				whole[is.Node] = true
			}
		}
	}
	return len(whole) == len(m.c.Servers)
}

// neverWhole asks member asker about the mailbox's copy on back, which lost a block, until it is found short. No answer up to then may
// call it whole, nor may either other one's word on who holds what, by which copies are moved ([js.Server.Stores]).
//
// WHERE THE SHORT ONE LED AS ASKER STARTED, asker's copy is as short and can't find it so. Then it is asked until it finds either one
// short, which it does once the whole one leads. Two that are alike have had the half minute by then in which they prove each other.
func (m *usedMail) neverWhole(t *testing.T, asker, back int) {
	t.Helper()
	name, asks, began := m.c.Configs[back].ServerName, m.c.Client(t, asker), time.Now()
	eventually(t, 5*time.Minute, name+"'s copy to be found short, or its own by the one that asks", func() bool {
		got, err := asks.OthersLack(t.Context())
		if _, heard := got.Heard[raftpeer.IDOf(name)]; err != nil || !heard {
			return false
		}
		lacks := slices.Contains(got.Lacking[m.stream], name)
		if !lacks && !slices.Contains(got.Uncompared[m.stream], name) {
			t.Fatalf("a mailbox that lost a block is taken for whole: %+v; %s", got, m.held(t))
		}
		alike := !brokertest.HasBlock(t, m.c.Configs[asker].StoreDir, m.stream, m.lost)
		for i, srv := range m.c.Servers {
			if i == back {
				continue
			}
			stores, err := srv.Stores(t.Context())
			if err != nil {
				return false
			}
			for _, is := range stores {
				askers := is.Node == m.c.Configs[asker].ServerName
				if (is.Node == name || alike && askers) && is.Copies[m.stream].Whole {
					t.Fatalf("%s says that %s holds all of the mailbox: %s", m.c.Configs[i].ServerName, is.Node, m.held(t))
				}
				lacks = lacks || askers && i == asker && is.Copies[m.stream].Short
			}
		}
		return lacks
	})
	t.Logf("that took %s", time.Since(began).Round(time.Second)) //fixedwait:measure what the log says
}

// OF A MAILBOX IN USE A WHOLE COPY IS LET GO after a crash though single looks call it short now and then, AND A SHORT
// ONE NEVER IS though some call it whole: not after a clean stop either, nor by another member, which has only just
// started and saw nothing of the crash.
//
// NOT PARALLEL, as TestAMemberWhoseCopyIsShortGivesUpTheLead.
//
// Mutation: look at it no closer; judge it by its count alone; or have any clean stop end a crash.
func TestAShortMailboxInUseIsNeverTakenForWhole(t *testing.T) {
	const back, other = 1, 2
	m := mailInUse(t, js.Config{SyncAlways: true})
	c, stream := m.c, m.stream
	name, dir := c.Configs[back].ServerName, c.Configs[back].StoreDir
	crashes := func(costs func()) {
		t.Helper()
		c.StopMember(back)
		forgetsItsStop(t, dir)
		costs()
		c.restartServer(t, back)
	}
	// asked asks member until done, of each answer in which the one that crashed had a part.
	asked := func(member int, what string, done func(shortcopy.Others) bool) {
		t.Helper()
		asks := c.Client(t, member)
		eventually(t, 2*time.Minute, what, func() bool {
			got, err := asks.OthersLack(t.Context())
			_, heard := got.Heard[raftpeer.IDOf(name)]
			return err == nil && heard && done(got)
		})
	}
	crashes(func() {})
	asked(0, "a mailbox that lost nothing to be whole", func(got shortcopy.Others) bool {
		return len(got.Settling)+len(got.Lacking) == 0 && !slices.Contains(got.Uncompared[stream], name)
	})

	m.heavy.Store(true)
	crashes(func() { brokertest.LoseBlock(t, dir, stream, m.lost) })
	m.neverWhole(t, 0, back)
	c.StopMember(back)
	c.StopMember(other)
	c.restartServer(t, other)
	// A WHOLE ONE LEADS FIRST. The short one would cut the other one down to its own copy, which is the case after this one.
	eventually(t, time.Minute, "a whole copy to lead", func() bool {
		return c.Servers[0].LeadsStream(stream) || c.Servers[other].LeadsStream(stream)
	})
	c.restartServer(t, back)
	m.neverWhole(t, other, back)
	if !brokertest.HasBlock(t, c.Configs[other].StoreDir, stream, m.lost) {
		t.Error("the one that asks was cut down itself, so it can't tell what the short one lacks")
	}
	if brokertest.HasBlock(t, dir, stream, m.lost) {
		t.Error("the block that was lost is back, so nothing here was short")
	}
}

// twoShort is a mailbox in use of which the members back and other lack the same letters, and only the third has all. Back lost a block
// and leads, and other started beside it: a member that starts beside a short leader drops what that one lacks. leads has a member lead.
func twoShort(t *testing.T, back, other int) (m *usedMail, leads func(member int)) {
	t.Helper()
	m = mailInUse(t, js.Config{SyncAlways: true, RefillSettled: time.Second})
	c, dir := m.c, m.c.Configs[back].StoreDir
	conn, _ := memberAPI(t, c, 3-back-other)
	m.heavy.Store(true)
	// THE OTHER ONE IS AWAY UNTIL THE LOG NO LONGER HOLDS WHAT IT MISSED, so it takes on the leader's state, not single letters.
	c.StopMember(other)
	leads = func(member int) {
		t.Helper()
		asked := time.NewTicker(time.Second) //fixedwait:liveness how often an election that came to another one is asked for again
		defer asked.Stop()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		for !c.Servers[member].LeadsStream(m.stream) {
			askToLead(t, conn, m.stream, c.Configs[member].ServerName)
			select {
			case <-asked.C:
			case <-ctx.Done():
				t.Fatalf("%s doesn't come to lead: %s", c.Configs[member].ServerName, m.held(t))
			}
		}
	}
	// BACK GIVES THE LEAD AWAY where it finds a fuller one: just as it starts itself, which fills it again, or as the other one does,
	// which then took on a whole copy. Either way it all goes once more.
	for range 5 {
		c.StopMember(back)
		if brokertest.HasBlock(t, dir, m.stream, m.lost) {
			forgetsItsStop(t, dir)
			brokertest.LoseBlock(t, dir, m.stream, m.lost)
		}
		c.restartServer(t, back)
		leads(back)
		c.StopMember(back) // Its log begins at its own state after that.
		c.restartServer(t, back)
		leads(back)
		// A COPY THAT WAS FILLED AGAIN HAS NOTHING TO GIVE THE LEAD AWAY FOR, and its member would be waited for in vain.
		if brokertest.HasBlock(t, dir, m.stream, m.lost) {
			t.Logf("the one that lost a block was filled again: %s", m.held(t))
			continue
		}
		// SO THE TWO ARE BESIDE EACH OTHER FOR NEARLY A MINUTE: else the short one may give the lead away before the wrong rule proves them.
		m.givesLead(t, 3-back-other)
		leads(back)
		c.restartServer(t, other)
		dropped := m.drops(t, other)
		t.Logf("the other one started beside %s, and dropped what that lacks: %v", m.held(t), dropped)
		if dropped {
			return m, leads
		}
		c.StopMember(other)
	}
	t.Fatalf("the other one never drops what its leader lacks: %s", m.held(t))
	return nil, nil
}

// givesLead waits for a short leader to give the lead to member, whose copy is whole. IT GIVES IT TO THE SAME ONE ONLY A MINUTE AFTER THAT,
// and else at its next look, whenever that comes: so whoever wants it to lead for a while has it give the lead away first.
func (m *usedMail) givesLead(t *testing.T, member int) {
	t.Helper()
	eventually(t, 2*time.Minute, "the short one to give the lead to the whole one", func() bool { return m.c.Servers[member].LeadsStream(m.stream) })
}

// drops waits for member's copy to drop the block that one lost, and is whether it did within half a minute of its start.
func (m *usedMail) drops(t *testing.T, member int) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	looks := time.NewTicker(100 * time.Millisecond) //fixedwait:liveness how often the files are looked at
	defer looks.Stop()
	for brokertest.HasBlock(t, m.c.Configs[member].StoreDir, m.stream, m.lost) {
		select {
		case <-looks.C:
		case <-ctx.Done():
			return false
		}
	}
	return true
}

// TWO COPIES THAT ARE SHORT ALIKE VOUCH FOR NEITHER. A member that starts beside a short leader drops what that one lacks, however
// cleanly it had stopped, so the two are alike from then on. For as long as the third alone has everything, neither may be told that
// the other is whole. AND NOTHING IS LOST IN THE END: whoever restarts the one that both alarms name, until none is left, has every
// letter in all three again. Here the other short one leads at the first restart, which then heals nothing.
//
// NOT PARALLEL, as TestAMemberWhoseCopyIsShortGivesUpTheLead.
//
// Mutation: have meetsAll ask it of no mailbox; or leave it out that a copy was cut down, in vouches and at both places in vouched at once.
func TestAMailboxCutDownByAShortLeaderVouchesForNone(t *testing.T) {
	const whole, back, other = 0, 1, 2
	m, leads := twoShort(t, back, other)
	c := m.c
	// NO LETTER COMES MEANWHILE, so the two that are alike rest at the same entry all along, and by the wrong rule each would prove
	// the other after half a minute. The whole one leads only after a whole one. While letters come the two may not meet before that,
	// and a wrong answer would never be seen.
	m.still.Store(true)
	m.neverWhole(t, other, back)

	m.heavy.Store(false)
	m.still.Store(false)
	clients := make([]*js.Queue, len(c.Servers))
	refills := func(member int) {
		clients[member] = c.Client(t, member)
		clients[member].RefillShortCopies(t.Context())
	}
	for i := range c.Servers {
		refills(i)
	}
	said := make([]string, len(c.Servers)) // What each alarm says.
	waits := func() (out string) {
		for member, why := range said {
			out += "\n" + c.Configs[member].ServerName + ": " + cmp.Or(why, "no alarm")
		}
		return out
	}
	before, changed := "", time.Now()
	alarms := func() {
		for member, asks := range clients {
			said[member] = ""
			for _, short := range asks.ShortCopies() {
				if short.Stream == m.stream {
					said[member] = short.Refill
				}
			}
			// ITS START BESIDE A SHORT LEADER would cost the last whole copy.
			if strings.Contains(said[member], "restart member "+c.Configs[whole].ServerName) {
				t.Fatalf("%s has the one restarted that alone holds everything: %q; %s", c.Configs[member].ServerName, said[member], m.held(t))
			}
		}
		if is := waits(); is != before {
			before, changed = is, time.Now()
		}
		// ONE THAT WAITS FOR WHAT NOBODY DOES waits for good: a copy is compared within two minutes.
		if time.Since(changed) > 3*time.Minute && strings.Contains(before, "not refilled") { //fixedwait:measure how long the alarms have said the same
			t.Fatalf("nothing changes any more, and each waits:%s", before)
		}
	}
	defer func() {
		if t.Failed() {
			t.Logf("the alarms at the end:%s\n%s", waits(), m.held(t))
		}
	}()
	restarts, due := 0, true // Whether they stopped naming one since the last restart.
	eventually(t, 8*time.Minute, "the restarts that the alarms ask for to end them", func() bool {
		alarms()
		named := slices.IndexFunc(c.Configs, func(cfg js.Config) bool {
			names := "have short copies: restart member " + cfg.ServerName
			return strings.Contains(said[back], names) && strings.Contains(said[other], names)
		})
		if named < 0 {
			due = true
			return said[whole]+said[back]+said[other] == "" && m.allWhole(t)
		}
		if !due {
			return false
		}
		due = false
		if restarts++; restarts == 1 {
			beside := back + other - named // It lacks the same, so this restart heals nothing.
			leads(beside)
			m.givesLead(t, whole)
			leads(beside)
		}
		t.Logf("both alarms name %s, which is restarted", c.Configs[named].ServerName)
		c.StopMember(named)
		c.restartServer(t, named)
		refills(named)
		return false
	})
	if restarts < 2 {
		t.Error("one restart ended them, beside a leader that lacks the same")
	}
	_, api := memberAPI(t, c, whole)
	for i := range c.Servers {
		leads(i)
		made, err := api.Stream(t.Context(), m.stream)
		if err != nil {
			t.Fatal(err)
		}
		info, err := made.Info(t.Context(), jetstream.WithSubjectFilter(m.stream+".waits"))
		if err != nil || info.State.Subjects[m.stream+".waits"] != uint64(m.waiting) {
			t.Errorf("%s holds %d letters that wait (%v), want all %d", c.Configs[i].ServerName, info.State.Subjects[m.stream+".waits"], err, m.waiting)
		}
	}
}
