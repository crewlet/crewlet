package jetstreamtest

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/logging"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/raftpeer"
)

// A MEMBER BROUGHT BACK IS THE SAME MEMBER: on its own route port and under its
// own name, routed to every peer again, counted by the metadata group as the
// voter it was, and serving the replicated records written while it was down —
// what a fleet's node restarting over its own files is, and what Gitlet's
// multi-node suite kills and restarts a member as.
//
// NOT PARALLEL, for the reason TestAMemberGoneForGoodIsRemovedAfterEverySurvivorRestarted
// gives: the member comes back on the route port it had, and a cluster another
// case reserved ports for in the same moment could take it while it is down.
func TestARestartedMemberRejoinsAsItself(t *testing.T) {
	c := StartCluster(t, 3, js.Config{})
	leaderOf(t, c)
	const member = 2
	q := c.Client(t, 0)
	spec := js.DomainStream{Name: "CREWLET_RESTART_LOG", Subjects: []string{"crewlet.restart.>"},
		MaxBytes: 1 << 20, Duplicates: time.Minute}
	if err := q.EnsureDomainStream(t.Context(), spec); err != nil {
		t.Fatalf("provision a replicated log: %v", err)
	}
	log, err := q.DomainLog(t.Context(), spec.Name)
	if err != nil {
		t.Fatalf("open the log: %v", err)
	}
	appendN := func(from, to int) {
		t.Helper()
		for n := from; n < to; n++ {
			if err := landAppend(t.Context(), c, log, spec.Name, "crewlet.restart.a", fmt.Sprintf("m-%d", n),
				[]byte(fmt.Sprintf("record %d", n))); err != nil {
				t.Fatalf("append record %d: %v", n, err)
			}
		}
	}
	appendN(0, 5)

	c.StopMember(member)
	// WRITTEN WHILE IT IS DOWN, so what it serves once back is what it
	// caught up on rather than what it held.
	appendN(5, 10)
	back := c.RestartMember(t, member)

	// ITS OWN ROUTE PORT, asked as a peer asks it: what answers on the port its
	// peers dial must be this member, or no peer would ever route to it.
	if got, want := routeListener(t, c.Configs[member].ClusterHost, c.Configs[member].ClusterPort),
		c.Configs[member].ServerName; got != want {
		t.Errorf("the route port its peers dial, %d, is answered by %q, not the restarted member %q",
			c.Configs[member].ClusterPort, got, want)
	}
	others := []string{c.Configs[0].ServerName, c.Configs[1].ServerName}
	deadline := time.Now().Add(30 * time.Second)
	for !routesTo(c.Servers[member].RoutePeers(), others) {
		if time.Until(deadline) <= 0 { //fixedwait:measure a poll's own deadline
			t.Fatalf("the restarted member routes to %v, want %v", c.Servers[member].RoutePeers(), others)
		}
		time.Sleep(50 * time.Millisecond) //fixedwait:liveness
	}
	group := awaitGroup(t, c.Servers[member], func(g js.MetaGroup) bool {
		return g.Leader != "" && len(g.Peers) == 3
	})
	if !group.Counts(raftpeer.IDOf(c.Configs[member].ServerName)) {
		t.Errorf("the metadata group no longer counts the restarted member: %+v", group.Peers)
	}

	backLog, err := back.DomainLog(t.Context(), spec.Name)
	if err != nil {
		t.Fatalf("open the log through the restarted member: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_, last, err := backLog.Bounds(ctx)
	if err != nil || last != 10 {
		t.Fatalf("through the restarted member the log ends at %d (%v), want 10", last, err)
	}
	for seq := uint64(1); seq <= last; seq++ {
		_, payload, _, ok, err := backLog.At(ctx, seq)
		if want := fmt.Sprintf("record %d", seq-1); err != nil || !ok || string(payload) != want {
			t.Errorf("record %d through the restarted member = %q, %v, %v; want %q", seq, payload, ok,
				err, want)
		}
	}
}

// A SURVIVOR RESTARTS WHILE ANOTHER MEMBER IS LOST: the two that are left of three start on
// each other, one after the other as a rolling upgrade restarts them, though their files count
// five copies. Held up for the lost one, or for one that never was, the first restart after a
// machine died would have stopped the whole fleet.
//
// WITH EVERY COPY IT HOLDS LED: the one still up had no majority without it, so what the
// stopped one led is elected again, four to nine seconds on, and a boot reads at once.
//
// NOT PARALLEL, as TestARestartedMemberRejoinsAsItself is not: this reads the process's log.
//
// Mutations: have a start wait for every member ([js] startNeeds), or for a majority of its
// file's; have it look for no leader; have it go on without a member and say nothing.
func TestASurvivorRestartsBesideALostMember(t *testing.T) {
	var said unreachedLines
	logging.SetFile(logging.FileSink{Writer: &said})
	t.Cleanup(func() { logging.SetFile(logging.FileSink{}) })
	c := StartCluster(t, 3, js.Config{})
	// THE LEADER OF THE METADATA RESTARTS LAST: it answers the first at once, so nothing
	// but the wait for the logs' leaders holds that one up while they elect. Enough logs
	// that it led some.
	leader := leaderOf(t, c)
	first, lost := (leader+1)%3, (leader+2)%3
	specs := make([]js.DomainStream, 24)
	q := c.Client(t, first)
	for n := range specs {
		specs[n] = js.DomainStream{Name: fmt.Sprintf("CREWLET_SURVIVOR_LOG_%d", n),
			Subjects: []string{fmt.Sprintf("crewlet.survivor.%d.>", n)}, MaxBytes: 1 << 20, Duplicates: time.Minute}
		if err := q.EnsureDomainStream(t.Context(), specs[n]); err != nil {
			t.Fatalf("provision a replicated log: %v", err)
		}
	}
	if err := q.Stop(t.Context()); err != nil {
		t.Fatalf("stop the client of the member to restart: %v", err)
	}
	for n, i := range []int{first, first, leader} {
		// ONCE WITH EVERY MEMBER THERE, where nothing is waited five seconds for.
		if n == 1 {
			c.StopMember(lost)
		}
		c.StopMember(i)
		back := c.RestartMemberWith(t, i, func(cfg *js.Config) {
			if n > 0 {
				cfg.Replicas = 5
			}
		})
		if led, unled, err := c.Servers[i].Held(); err != nil || len(unled) > 0 || len(led) < len(specs) {
			t.Errorf("start %d: member %d is ready with %d of %d logs led, and %v without a leader (%v)",
				n, i, len(led), len(specs), unled, err)
		}
		log, err := back.DomainLog(t.Context(), specs[n].Name)
		if err != nil {
			t.Fatalf("start %d: open the log through member %d: %v", n, i, err)
		}
		if err := landAppend(t.Context(), c, log, specs[n].Name, fmt.Sprintf("crewlet.survivor.%d.a", n),
			"m", []byte("a record")); err != nil {
			t.Fatalf("start %d: append through member %d: %v", n, i, err)
		}
		if got := said.Load(); got != int64(n) {
			t.Errorf("start %d: %d lines so far say a start goes on without a member, want one for each that did",
				n, got)
		}
	}
}

// unreachedLines counts the log's lines that say a start goes on without a member.
type unreachedLines struct{ atomic.Int64 }

func (l *unreachedLines) Write(lines []byte) (int, error) {
	l.Add(int64(bytes.Count(lines, []byte("jetstream_member_unreached"))))
	return len(lines), nil
}

// A FLEET'S READER RESET ON A TRIMMED LOG STARTS WHERE THE LOG DOES, and one reset past the
// log's end where it was asked to, over and over under its one name: the metadata log
// applies each delete before the next create, and what the broker answers of the new one is
// taken for its place, not for the deleted reader's.
func TestAFleetsReaderResetOnATrimmedLogStartsWhereTheLogDoes(t *testing.T) {
	c := StartCluster(t, 3, js.Config{})
	leaderOf(t, c)
	q := c.Client(t, 0)
	spec := js.DomainStream{Name: "CREWLET_TRIMMED_LOG", Subjects: []string{"crewlet.trimmed.>"},
		MaxBytes: 1 << 20, Duplicates: time.Minute}
	if err := q.EnsureDomainStream(t.Context(), spec); err != nil {
		t.Fatalf("provision a replicated log: %v", err)
	}
	log, err := q.DomainLog(t.Context(), spec.Name)
	if err != nil {
		t.Fatalf("open the log: %v", err)
	}
	for n := range 8 {
		if err := landAppend(t.Context(), c, log, spec.Name, "crewlet.trimmed.a", fmt.Sprintf("m-%d", n),
			[]byte("a record")); err != nil {
			t.Fatalf("append record %d: %v", n, err)
		}
	}
	if err := log.Purge(t.Context(), 5); err != nil {
		t.Fatalf("trim the log below 5: %v", err)
	}
	reader, err := q.DomainConsumer(t.Context(), spec.Name, "node-a", 0)
	if err != nil {
		t.Fatalf("open the reader: %v", err)
	}
	for round := range 5 {
		if err := reader.Reset(t.Context(), 12); err != nil {
			t.Fatalf("round %d: reset past the log's end: %v", round, err)
		}
		if err := reader.Reset(t.Context(), 1); err != nil {
			t.Fatalf("round %d: reset below the log's first record: %v", round, err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		msgs, err := reader.Fetch(ctx, 1, 0, 30*time.Second)
		cancel()
		if err != nil || len(msgs) != 1 || msgs[0].Seq != 5 {
			t.Fatalf("round %d: the reader was handed %v (%v), want the record at 5", round, msgs, err)
		}
	}
}

// landAppend appends one record to the replicated log named stream through log
// and answers once it has landed, asking again under the same message id.
//
// NOBODY ANSWERING IS NOT A REFUSAL: a member coming or going leaves a window
// (election up to nine seconds, server/raft.go, then the leader's interest
// reaching this member, server/route.go) in which a publish meets no responders
// and the client gives up after half a second. The engine's writer reads that
// as no answer (internal/statelog's classify) and publishes again under the
// same operation id, so this asks again under the same message id, which the
// duplicate window collapses. At most [jsprovision.LookupBudget], the longest
// silence the server keeps: past it the error names who believes they lead the
// stream. Anything but silence is answered at once.
func landAppend(ctx context.Context, c *Cluster, log *js.DomainLog, stream, subject, msgID string, body []byte) error {
	deadline := time.Now().Add(jsprovision.LookupBudget)
	for {
		_, _, err := log.Append(ctx, subject, msgID, nil, body)
		switch {
		case err == nil:
			return nil
		case !jsprovision.Unanswered(ctx, err) && !errors.Is(err, jetstream.ErrNoStreamResponse):
			return err
		case time.Until(deadline) <= 0: //fixedwait:measure a poll's own deadline
			return fmt.Errorf("still unanswered after %s, the longest silence the server keeps, with %v "+
				"leading the stream: %w", jsprovision.LookupBudget, c.streamLeaders(stream), err)
		}
	}
}

// streamLeaders names the members that believe, right now, that they lead
// stream: asked of each in process, so a member that does not lead it says so
// rather than staying silent ([js.Server.LeadsStream]).
func (c *Cluster) streamLeaders(stream string) []string {
	var leaders []string
	for i, srv := range c.Servers {
		if srv.LeadsStream(stream) {
			leaders = append(leaders, c.Configs[i].ServerName)
		}
	}
	return leaders
}

// routeListener dials a member's route port as a peer does and answers the
// server name in the INFO a route listener opens every connection with.
//
// THE PEER'S VIEW, never the member's own report of what it bound: a peer
// knows a member only by the port it dials, so that is the fact a member
// brought back has to hold.
func routeListener(t *testing.T, host string, port int) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var d net.Dialer
	dialled, err := d.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		t.Fatalf("dial the route port %d: %v", port, err)
	}
	conn := tls.Client(dialled, keysOf(t, harnessRing).Link("crewlet-route/1", nil))
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetReadDeadline(deadline)
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatalf("read the INFO the route port %d opens with: %v", port, err)
	}
	payload, ok := strings.CutPrefix(strings.TrimSpace(line), "INFO ")
	if !ok {
		t.Fatalf("the route port %d opened with %q, not an INFO", port, line)
	}
	var info struct {
		Name string `json:"server_name"`
	}
	if err := json.Unmarshal([]byte(payload), &info); err != nil {
		t.Fatalf("decode the INFO the route port %d opened with: %v", port, err)
	}
	return info.Name
}

// routesTo reports whether peers names every one of want.
func routesTo(peers, want []string) bool {
	for _, w := range want {
		if !slices.Contains(peers, w) {
			return false
		}
	}
	return true
}
