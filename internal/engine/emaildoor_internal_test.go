package engine

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/email/door"
	"github.com/crewlet/crewlet/internal/email/mailserver"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/sourcetree"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/walled"
)

// A COMPANY WITHOUT EMAIL MISSES NO MAIL SERVER, and one with it does: the fleet's check for a
// role that nobody runs asks this on every sweep. Nobody has to give a node the role, or take
// it from one, for a company whose agents have no email.
//
// Mutations: need the role for every company; need it for none.
func TestACompanyWithoutEmailMissesNoRole(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		company *Company
		needed  bool
	}{
		"no company yet":  {nil, false},
		"no word of it":   {&Company{Config: &config.Company{}}, false},
		"email on":        {emailCompany(t, emailDoc), true},
		"email off again": {emailCompany(t, strings.Replace(emailDoc, "enabled: true", "enabled: false", 1)), false},
	} {
		e := &Engine{}
		if tc.company != nil {
			e.epoch.current.Store(tc.company)
		}
		if got := e.roleNeeded(placement.RoleMail); got != tc.needed {
			t.Errorf("%s: a mail server is needed %v, want %v", name, got, tc.needed)
		}
	}
}

// portRig is a mail server whose tests say what the case has them say and whose port is a real one
// of this machine, in real time. Whoever connects is brought by a load balancer on this machine that
// has to say who it is, unless the case has them come from somewhere else.
type portRig struct {
	*testing.T
	e     *Engine
	fleet *coordmem.Fleet
	seen  *metrics.Recorder

	mu      sync.Mutex
	sockets []*net.TCPListener // each time the port was opened
	from    netip.Addr         // where they come from, the zero address for where they do
}

// meets has e meet a world in which nobody answers, but for what the case changes of it.
func meets(e *Engine, change func(*emailWorld)) {
	world := e.emailOutside()
	change(&world)
	e.email.world = &world
}

// testsCalled are the tests of a mail server called names, as every server has them.
func testsCalled(t *testing.T, e *Engine, names ...string) []emailTest {
	t.Helper()
	tests := slices.DeleteFunc(e.emailTests(), func(test emailTest) bool { return !slices.Contains(names, test.name) })
	if len(tests) != len(names) {
		t.Fatalf("of the tests %q a mail server has %d", names, len(tests))
	}
	return tests
}

// theTests are [testsCalled], but that each says yes.
func theTests(t *testing.T, e *Engine, names ...string) []emailTest {
	t.Helper()
	tests := testsCalled(t, e, names...)
	for i := range tests {
		tests[i].run = (&scriptedTest{answer: coord.MailYes}).test("", false, false).run
	}
	return tests
}

// newPortRig starts a mail server with the tests called names ([theTests]), and waits for its port.
func newPortRig(t *testing.T, names ...string) *portRig {
	t.Helper()
	r := &portRig{T: t, fleet: coordmem.NewFleet()}
	r.e = emailNode(r.fleet, "node-a", emailCompany(t, emailDoc))
	r.e.boot.Mail.TrustedProxies = []string{"127.0.0.1"}
	r.e.adoptEmailStop(t.Context(), nil)
	r.e.adoptCompanyHold(t.Context(), nil)
	var err error
	if r.seen, err = metrics.New(); err != nil {
		t.Fatal(err)
	}
	r.e.metrics, r.e.email.book = r.seen, newSharedBook()
	meets(r.e, func(w *emailWorld) { w.listen, w.client, w.machine = r.listen, r.client, "worker-3" })
	r.e.email.tests = theTests(t, r.e, names...)
	r.e.startEmail(t.Context())
	t.Cleanup(r.e.stopEmail)
	r.opened(1)
	return r
}

func (r *portRig) listen(ctx context.Context, _ string) (*net.TCPListener, error) {
	socket, err := listenAt(ctx, "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sockets = append(r.sockets, socket)
	return socket, nil
}

func (r *portRig) client(conn *net.TCPConn) netip.Addr {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.from.IsValid() {
		return r.from
	}
	return clientOf(conn)
}

// last is the port as it was opened last, and how often it was.
func (r *portRig) last() (*net.TCPListener, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.sockets) == 0 {
		return nil, 0
	}
	return r.sockets[len(r.sockets)-1], len(r.sockets)
}

// opened waits until the port was opened for the n-th time.
func (r *portRig) opened(n int) {
	r.Helper()
	waitFor(r.T, fmt.Sprintf("the port to be opened %d times", n), func() bool { _, times := r.last(); return times == n })
}

// isShut is whether the port as it was opened last is shut.
func (r *portRig) isShut() bool {
	socket, _ := r.last()
	raw, err := socket.SyscallConn()
	return err != nil || raw.Control(func(uintptr) {}) != nil
}

// hears is the first line that whoever connects to the port hears. The load balancer that brings
// them says something else than whose connection it is, which nobody is let in with.
func (r *portRig) hears() string {
	r.Helper()
	socket, _ := r.last()
	conn, err := new(net.Dialer).DialContext(r.Context(), "tcp", socket.Addr().String())
	if err != nil {
		r.Fatalf("connect to the port: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(time.Minute)) // so that silence fails the case and doesn't hang it
	defer func() { _ = conn.Close() }()
	r.mu.Lock()
	brought := !r.from.IsValid()
	r.mu.Unlock()
	if brought {
		// AS MUCH AS THE SHORTEST LINE HAS, so that nothing is left unread, which ends a connection
		// with less than what was said over it.
		if _, err := conn.Write([]byte("GET / HTTP/1.1\n")); err != nil {
			r.Fatalf("speak at the port: %v", err)
		}
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		r.Fatalf("whoever connects hears %q and then %v", line, err)
	}
	return strings.TrimSpace(line)
}

// counted is how many connections came to each outcome.
func (r *portRig) counted() map[door.Outcome]int {
	out := map[door.Outcome]int{}
	for _, s := range r.seen.Read() {
		if s.Name == metrics.EmailConnections {
			out[door.Outcome(s.Attrs["outcome"])] = int(s.Total)
		}
	}
	return out
}

const (
	comesUnnamed = "421 4.7.0 This connection doesn't say which server it comes from, so nobody can tell who wrote. Try again later." + turnTo
	comesLater   = "421 4.3.2 The message can't be taken at the moment. Try again later." + turnTo

	// turnTo is where a person can turn, which each such line ends with.
	turnTo = " Contact: https://example.com/contact"
)

// WHAT AGENTS WRITE LEAVES WHILE ONE SERVER CAN HAVE IT READ AND ONE SENDS, which may be two: the steps
// of an email run on any server that works on them, behind a shut door too. A model that only can't tell is
// asked all the same.
//
// Mutation: take a server that sends for enough, ask one server for both, or ask the model of one that does
// no work.
func TestWhatAgentsWriteLeavesOnceItIsReadAndSent(t *testing.T) {
	t.Parallel()
	server := func(works, sends bool, model coord.MailAnswer) *coord.MailStatus {
		return &coord.MailStatus{State: coord.MailShut, Works: works, Sends: sends, Tests: []coord.MailTest{{Name: emailModelTest, Answer: model}}}
	}
	reads, sends := server(true, false, coord.MailYes), server(true, true, coord.MailNo)
	for name, c := range map[string]struct {
		servers []*coord.MailStatus
		want    bool
	}{
		"one does both":                    {[]*coord.MailStatus{server(true, true, coord.MailYes)}, true},
		"nobody can tell of its model":     {[]*coord.MailStatus{server(true, true, coord.MailCantTell)}, true},
		"its model is away":                {[]*coord.MailStatus{sends}, false},
		"its way out is shut":              {[]*coord.MailStatus{reads}, false},
		"one reads and another sends":      {[]*coord.MailStatus{sends, reads}, true},
		"the one that reads does no work":  {[]*coord.MailStatus{sends, server(false, false, coord.MailYes)}, false},
		"there is no mail server that ran": {nil, false},
	} {
		if got := EmailLeaves(c.servers); got != c.want {
			t.Errorf("where %s what agents write leaves is %t, want %t", name, got, c.want)
		}
	}
}

// THE PORT IS OPEN ONLY WHILE ALL OF IT HOLDS: email is on, nobody stopped it, the company isn't on
// hold, and no test that shuts the door says no. It shuts as soon as one of them ends, and opens
// again once all hold. A no of any other test shuts nothing.
//
// Mutations, each red: open the port whatever the door says; leave it open after the need; keep
// it shut once it was; shut it at any no.
func TestThePortIsOpenOnlyWhileAllHolds(t *testing.T) {
	t.Parallel()
	r := newPortRig(t, "builds", "dns")
	on, off := emailCompany(t, emailDoc), emailCompany(t, strings.Replace(emailDoc, "enabled: true", "enabled: false", 1))
	says := func(name string, answer coord.MailAnswer) func() {
		return func() { r.e.foundEmailTest(t.Context(), name, coord.MailTest{Answer: answer, Said: "as told"}) }
	}
	runs := func(c *Company) func() { return func() { r.e.epoch.current.Store(c); r.e.kickEmail() } }
	for i, ends := range []struct {
		what     string
		off, now func()
	}{
		{"a test that shuts", says("builds", coord.MailNo), says("builds", coord.MailYes)},
		{"a stop", func() { r.e.adoptEmailStop(t.Context(), &coord.EmailStop{By: "jane-doe"}) }, func() { r.e.adoptEmailStop(t.Context(), nil) }},
		{"the company's hold", func() { r.e.adoptCompanyHold(t.Context(), billingHold()) }, func() { r.e.adoptCompanyHold(t.Context(), nil) }},
		{"the switch", runs(off), runs(on)},
	} {
		if got := r.hears(); got != comesUnnamed || r.isShut() {
			t.Fatalf("before %s whoever connects hears %q", ends.what, got)
		}
		says("dns", coord.MailNo)()
		if got := r.hears(); got != comesUnnamed {
			t.Errorf("with a no that shuts nothing whoever connects hears %q", got)
		}
		says("dns", coord.MailYes)()
		ends.off()
		waitFor(t, "the port to shut for "+ends.what, r.isShut)
		if _, times := r.last(); times != i+1 {
			t.Errorf("after %s the port was opened %d times, want %d", ends.what, times, i+1)
		}
		ends.now()
		r.opened(i + 2)
	}
	if got := r.counted(); got[door.NoProxyLine] != 8 || len(got) != 1 {
		t.Errorf("eight whom a load balancer didn't name are counted as %v", got)
	}
}

// WHOEVER HEARS FIRST THAT EMAIL IS OFF DROPS WHAT EVERY TEST FOUND, the worker that has the port open
// or that of any test. The others hear of it in their own time, and email that is on again by then opens
// the port once every test was asked again, and not on what one found before.
//
// Mutations, each red: have the worker of a test drop its own answer alone, or the one of the port none.
func TestWhoeverHearsFirstThatEmailIsOffDropsEveryAnswer(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"door", "test builds", "test dns"} {
		t.Run(first, func(t *testing.T) {
			t.Parallel()
			e := emailNode(coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))
			e.adoptEmailStop(t.Context(), nil)
			e.adoptCompanyHold(t.Context(), nil)
			e.email.tests = theTests(t, e, "builds", "dns")
			for _, test := range e.email.tests {
				e.askEmailTest(t.Context(), test)
			}
			if was := e.mailStatus(); was.State != coord.MailOpen || len(was.Tests) != 2 {
				t.Fatalf("with two tests that say yes the door is %+v", was)
			}
			workers := e.emailWorkers()
			at := slices.IndexFunc(workers, func(w emailWorker) bool { return w.name == first })
			if at < 0 {
				t.Fatalf("no worker is called %q", first)
			}
			workers[at].stop(t.Context())
			if now := e.mailStatus(); now.State != coord.MailOff || len(now.Tests) != 0 {
				t.Errorf("after %s heard that email is off the door is %s, and these answers stand: %+v", first, now.State, now.Tests)
			}
		})
	}
}

// A PROCESS THAT GETS PAST ITS LOCK SHUTS THE DOOR IN THAT MOMENT, wherever it did, and not at the
// next trial: the no names what it got past, the kernel and in a cluster whose that is, for whoever has
// to mend it, and when it was found, and an operator is told. Once a trial shows that the lock holds, the
// door opens again by itself.
//
// Mutations, each red: leave NotHeld out of the processes' options, wait for the next trial, keep the
// door shut for good, tell nobody, or leave out the machine of the cluster or when it was found.
func TestAnOpenTryShutsTheDoor(t *testing.T) {
	t.Parallel()
	r := newPortRig(t, "builds", emailLockTest)
	told := func() string {
		var out statelog.Reading
		r.e.emailDoorReading(t.Context(), &out)
		return out.EmailLockOpen
	}
	if got := told(); got != "" {
		t.Errorf("with a lock that holds an operator is told %q", got)
	}
	const past = "it could read a file (Linux 6.1.0), on the Kubernetes node worker-3"
	r.e.emailProcessOptions().NotHeld(fmt.Errorf("mailserver: proof: %w: %s", walled.ErrNotHeld, "it could read a file (Linux 6.1.0)"))
	if r.e.emailDoorOpen() {
		t.Fatal("a process got past its lock, and the door is open")
	}
	got := emailSays(r.e, emailLockTest)
	if got.Answer != coord.MailNo || !strings.Contains(got.Said, past) || got.Asked.IsZero() || told() != past {
		t.Errorf("the lock says %+v, and an operator is told %q", got, told())
	}
	r.e.foundEmailTest(t.Context(), emailLockTest, r.e.emailLockSays(context.DeadlineExceeded))
	if r.e.emailDoorOpen() || told() != past {
		t.Errorf("a trial without an end has the door open %v, and an operator is told %q", r.e.emailDoorOpen(), told())
	}
	waitFor(t, "the port to shut", r.isShut)
	r.e.foundEmailTest(t.Context(), emailLockTest, r.e.emailLockSays(nil))
	r.opened(2)
	r.e.foundEmailTest(t.Context(), "builds", coord.MailTest{Answer: coord.MailNo, Said: "as told"})
	if got := told(); got != "" || r.e.emailDoorOpen() {
		t.Errorf("once the lock holds again, and the door is shut for something else, an operator is told %q of the lock", got)
	}
}

// WHAT COMES UP ONCE EMAIL IS OFF MOVES NO DOOR: a process that got past its lock may end after its test was
// dropped, and an answer now would have a server without email say that its door is shut.
//
// Mutation: note what came up for a test that has no answer.
func TestWhatComesUpOnceEmailIsOffMovesNoDoor(t *testing.T) {
	t.Parallel()
	r := newPortRig(t, "builds", emailLockTest)
	off := func() bool { got := r.e.mailStatus(); return got.State == coord.MailOff && len(got.Tests) == 0 }
	r.e.adoptEmailStop(t.Context(), &coord.EmailStop{By: "jane-doe"})
	waitFor(t, "the door to be off", off)
	r.e.emailProcessOptions().NotHeld(fmt.Errorf("mailserver: reading: %w: it could read a file (Linux 6.1.0)", walled.ErrNotHeld))
	if !off() {
		t.Errorf("email is off, and the server says %+v", r.e.mailStatus())
	}
}

// AN EMAIL THAT BREAKS THE PROCESS IT IS OPENED IN IS REFUSED FOR GOOD, or its sender would bring it again
// for days and break one each time. Whatever else goes wrong is this server's own trouble, and "later".
//
// Mutations, each red: take nothing for such an email, or everything.
func TestAnEmailThatBreaksItsProcessIsRefusedForGood(t *testing.T) {
	t.Parallel()
	e := emailNode(coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))
	defer e.closeEmailProcesses()
	broken := e.emailDoorOptions(newSharedBook()).Broken
	for _, tc := range []struct {
		err error
		is  bool
	}{
		{fmt.Errorf("mailserver: reading: %w", &mailserver.Broken{Job: mailserver.JobReading, Why: mailserver.WhyCrashed}), true},
		{fmt.Errorf("mailserver: reading: %w", walled.ErrNotHeld), false},
		{mailserver.ErrNoRoom, false},
		{context.DeadlineExceeded, false},
	} {
		if got := broken(tc.err); got != tc.is {
			t.Errorf("%v: that it is the email's own fault is %v, want %v", tc.err, got, tc.is)
		}
	}
}

// EACH TEST DOES WHAT THE PAGE SAYS OF IT, in the order it stands there: how often it is asked, what its no
// does to a door that is open, and whether it keeps one shut. An administrator goes by the page, and nobody
// hears of a no that shuts nothing any more. A server that the name doesn't lead to is asked for two of them
// alone, and for its lock while something got past that. The status that every node reads has room for all.
//
// Mutations, each red: take `shuts`, `safe`, `sends`, `out`, `straight` or `always` from any of Engine.emailTests, or
// give it to another one; leave one out of what keeps email out behind an open door, or put another in; ask
// one more of a server that nobody meant, or its lock no more.
func TestEachTestDoesWhatThePageSaysOfIt(t *testing.T) {
	t.Parallel()
	page, err := os.ReadFile(filepath.Join(sourcetree.Root(t), "docs", "concepts", "email.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, table, _ := strings.Cut(string(page), "| Test | Yes when | Asked | A later no |\n|---|---|---|---|\n")
	table, _, _ = strings.Cut(table, "\n\n")
	rows := strings.Split(table, "\n")
	e := emailNode(coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))
	e.email.server.found = map[string]emailFound{emailAddressTest: {of: e.Company(), MailTest: coord.MailTest{Answer: coord.MailNo}}}
	tests := e.emailTests()
	if len(rows) != len(tests) || len(tests) > coord.MaxMailTests {
		t.Fatalf("the page has %d tests, and a mail server %d, of which its status holds %d", len(rows), len(tests), coord.MaxMailTests)
	}
	// These two are asked each minute as well, and keep for an hour by themselves what they found outside.
	keep := []string{"out_25", emailBoxesTest}
	asked, no := "", ""
	var elsewhere, out []string
	for i, test := range tests {
		cells := strings.Split(strings.Trim(rows[i], "| "), " | ")
		if len(cells) != 4 || cells[0] != "`"+test.name+"`" {
			t.Fatalf("where the server has the test `%s` the page has %q", test.name, rows[i])
		}
		if cells[2] != "the same" {
			asked = cells[2]
		}
		if cells[3] != "the same" {
			no = cells[3]
		}
		if want := asked == "every minute" || slices.Contains(keep, test.name); test.always != want {
			t.Errorf("`%s` is asked every minute while the door is open: %v, and the page says %q", test.name, test.always, asked)
		}
		does, behind, _ := strings.Cut(no, ", and behind a shut door ")
		ends, begins := does == "stops all email here", does == "ends nothing, and lets nothing begin"
		straight := does == "has each email that comes wait, and holds back sending, but for [a relay](#through-a-relay)"
		past := does == "leads every new email past this server and holds back sending"
		if test.shuts != (ends || does == "shuts the door") || test.safe != (ends || begins) ||
			test.sends != (straight || past || does == "holds back sending") || test.straight != straight ||
			(behind == "stops all email here") != (test.name == emailAddressTest) { // by [emailServer.leaveOut]
			t.Errorf("a no of `%s` shuts the door %v, is about the work itself %v and holds back sending %v, and the page says %q",
				test.name, test.shuts, test.safe, test.sends, no)
		}
		stands := coord.MailStatus{State: coord.MailOpen, Tests: []coord.MailTest{{Name: test.name, Answer: coord.MailNo}}}
		if takes := TakesEmail(&stands); takes == (past || strings.HasPrefix(does, "has each email that ")) {
			t.Errorf("behind an open door with a no of `%s` email is taken: %v, and the page says %q", test.name, takes, no)
		}
		if e.emailTestDue(test) {
			elsewhere = append(elsewhere, test.name)
		}
		if test.out {
			out = append(out, test.name)
		}
	}
	if !slices.Equal(elsewhere, []string{emailAddressTest, emailBoxesTest}) {
		t.Errorf("a server that the name doesn't lead to is asked %q", elsewhere)
	}
	e.email.told.gotPast("it could read a file (Linux 6.1.0)")
	tries := slices.DeleteFunc(tests, func(test emailTest) bool { return slices.Contains(elsewhere, test.name) || !e.emailTestDue(test) })
	if len(tries) != 1 || tries[0].name != emailLockTest {
		t.Errorf("once something got past its lock it is asked %d more", len(tries))
	}
	_, alone, _ := strings.Cut(string(page), "but for the three about the way out: ")
	alone, _, _ = strings.Cut(alone, " decide about sending alone.")
	if alone = strings.NewReplacer("`", "", " and ", ", ").Replace(alone); alone != strings.Join(out, ", ") {
		t.Errorf("no yes is needed of %q for a door to open, and the page says so of %q", out, alone)
	}
}

// EACH END OF A TRIAL SAYS WHAT IT IS ABOUT. A machine that has no such lock says so in one sentence, with
// the two places that have one, and in a cluster with whose Linux it is. A trial that came to no end, or for which the disk had no room, is no
// word about the lock, so what an operator was told of one that is open stands until a trial has
// shown that it holds.
//
// Mutations, each red: take any error for a lock that is open, or for no answer; end the alarm with a
// trial that shows nothing, or with an open lock that nobody says more of; leave out the machine.
func TestWhatATrialOfTheLockSays(t *testing.T) {
	t.Parallel()
	e := emailNode(coordmem.NewFleet(), "node-a", nil)
	const before = "it could read a file (Linux 6.1.0)"
	for name, tc := range map[string]struct {
		err    error
		answer coord.MailAnswer
		says   []string
		past   string
	}{
		"it holds": {nil, coord.MailYes, []string{"no file, no other program and nobody on the network"}, ""},
		"it does not": {fmt.Errorf("mailserver: a trial: %w: it could start a program (Linux 7.0.0-44-generic)", walled.ErrNotHeld), coord.MailNo,
			[]string{"it could start a program (Linux 7.0.0-44-generic).", "another server"}, "it could start a program (Linux 7.0.0-44-generic)"},
		"it does not, and that is all":   {walled.ErrNotHeld, coord.MailNo, []string{walled.ErrNotHeld.Error() + "."}, walled.ErrNotHeld.Error()},
		"there is none, and that is all": {walled.ErrNoLock, coord.MailNo, []string{walled.ErrNoLock.Error() + "."}, before},
		"there is none": {fmt.Errorf("mailserver: %w: it needs Linux, and this is darwin", walled.ErrNoLock), coord.MailNo,
			[]string{"it needs Linux, and this is darwin.", "a Linux server", "Kubernetes"}, before},
		"there is none on a cluster's machine": {fmt.Errorf("mailserver: %w: it needs Landlock (Linux 6.6.0)", walled.ErrNoLock), coord.MailNo,
			[]string{"it needs Landlock (Linux 6.6.0), on the Kubernetes node worker-1.", "a Linux server"}, before},
		"no room for it": {fmt.Errorf("a trial: %w: 512.0 MiB are free", mailserver.ErrNoRoom), coord.MailCantTell, []string{"`room`"}, before},
		"no end":         {fmt.Errorf("a trial: %w", context.DeadlineExceeded), coord.MailCantTell, []string{"within a minute"}, before},
		"something else": {errors.New("the proof says nothing"), coord.MailNo, []string{"the proof says nothing."}, before},
	} {
		e.email.told.past, e.email.world = before, &emailWorld{}
		if strings.Contains(name, "cluster") {
			e.email.world.machine = "worker-1"
		}
		got := e.emailLockSays(tc.err)
		if got.Answer != tc.answer || len(got.Said) > coord.MaxMailSaidBytes || !strings.HasSuffix(got.Said, ".") {
			t.Errorf("%s: %+v, want %s in a sentence", name, got, tc.answer)
		}
		for _, want := range tc.says {
			if !strings.Contains(got.Said, want) {
				t.Errorf("%s: it doesn't say %q: %s", name, want, got.Said)
			}
		}
		if e.email.told.past != tc.past {
			t.Errorf("%s: an operator is told of %q, want %q", name, e.email.told.past, tc.past)
		}
	}
}

// WHERE NO PROCESS CAN BE LOCKED IN NOTHING ELSE OF EMAIL IS TRIED: no model is asked a question that
// costs money, and no program or port is touched, for a server that will never take an email.
//
// Mutation: ask the tests whatever the machine can.
func TestNothingElseIsTriedWithoutALock(t *testing.T) {
	t.Parallel()
	e := emailNode(coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))
	var asked []string
	due := func(locks func() error) []string {
		asked = nil
		meets(e, func(w *emailWorld) { w.locks = locks })
		e.email.server.found = map[string]emailFound{emailAddressTest: {of: e.Company(), MailTest: coord.MailTest{Answer: coord.MailYes}}}
		for _, test := range e.emailTests() {
			if e.emailTestDue(test) {
				asked = append(asked, test.name)
			}
		}
		return asked
	}
	if got := due(func() error { return walled.ErrNoLock }); !slices.Equal(got, []string{emailAddressTest, emailBoxesTest, emailLockTest}) {
		t.Errorf("without a lock these are asked: %q", got)
	}
	if got := due(canLock); len(got) != len(e.emailTests()) {
		t.Errorf("the premise: with one only these are asked: %q", got)
	}
}

// A PORT THAT IS TAKEN STOPS NO NODE: the test says so, with the way out, everything else of the node
// goes on, and once the port is free the server opens it. Also where somebody takes it in the moment
// between the test and the opening.
//
// Mutations, each red: return the error out of the node's start, call it no answer, or say yes to a
// port that nobody tried.
func TestAPortInUseStopsNoNode(t *testing.T) {
	t.Parallel()
	other, err := listenAt(t.Context(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	e := emailNode(coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))
	e.adoptEmailStop(t.Context(), nil)
	e.adoptCompanyHold(t.Context(), nil)
	e.boot.Mail.Host, e.boot.Mail.Port = "127.0.0.1", other.Addr().(*net.TCPAddr).Port
	e.email.book = newSharedBook()
	meets(e, func(w *emailWorld) { w.listen = listenAt })
	port := emailTest{name: emailPortTest, always: true, shuts: true, run: e.testEmailPort}
	e.email.tests = []emailTest{port}
	e.startEmail(t.Context())
	defer e.stopEmail()
	waitFor(t, "the port's test to say no", func() bool { return emailSays(e, emailPortTest).Answer == coord.MailNo && !e.emailDoorOpen() })
	if got := emailSays(e, emailPortTest); !strings.Contains(got.Said, "Another program has port "+strconv.Itoa(e.boot.Mail.Port)) || !strings.Contains(got.Said, "`mail.host`") {
		t.Errorf("of a port that is taken it says %+v", got)
	}
	if got := e.testEmailPort(t.Context()); got.Answer != coord.MailNo { // and not only its opening
		t.Errorf("asked by itself the test says %+v", got)
	}
	_ = other.Close()
	e.askEmailTest(t.Context(), port)
	waitFor(t, "the port to be opened once it is free", func() bool {
		e.email.entrance.mu.Lock()
		defer e.email.entrance.mu.Unlock()
		return e.email.entrance.at != nil
	})
	if got := e.testEmailPort(t.Context()); got.Answer != coord.MailYes || !strings.Contains(got.Said, "firewall") {
		t.Errorf("while the server itself has the port open the test says %+v", got)
	}
}

// WHOEVER TAKES THE PORT BETWEEN ITS TEST AND ITS OPENING is found by the opening: that is a no like
// the test's own, and the door that had just opened shuts.
//
// Mutation: log the error and leave the door open, which nobody can come in by.
func TestAPortThatIsTakenAfterItsTestShutsTheDoor(t *testing.T) {
	t.Parallel()
	e := emailNode(coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))
	e.adoptEmailStop(t.Context(), nil)
	e.adoptCompanyHold(t.Context(), nil)
	e.email.book = newSharedBook()
	meets(e, func(w *emailWorld) {
		w.listen = func(context.Context, string) (*net.TCPListener, error) {
			return nil, &net.OpError{Op: "listen", Err: os.NewSyscallError("bind", syscall.EADDRINUSE)}
		}
	})
	e.email.tests = theTests(t, e, emailPortTest)
	e.startEmail(t.Context())
	defer e.stopEmail()
	waitFor(t, "the opening to say no", func() bool { return emailSays(e, emailPortTest).Answer == coord.MailNo })
	if e.emailDoorOpen() || !strings.Contains(emailSays(e, emailPortTest).Said, "Another program has port 25") {
		t.Errorf("with a port that didn't open the server says %+v", e.mailStatus())
	}
}

// EACH REASON WHY A PORT DOESN'T OPEN HAS ITS WAY OUT, in words that fit the server's record: an
// engine that isn't root hears of both ways to port 25, and one that has another port is told where
// other mail servers come to.
//
// Mutation: say the system's error alone.
func TestAPortThatDoesNotOpenSaysWhatToDo(t *testing.T) {
	t.Parallel()
	bind := func(no syscall.Errno) error {
		return &net.OpError{Op: "listen", Net: "tcp", Err: os.NewSyscallError("bind", no)}
	}
	for name, tc := range map[string]struct {
		err  error
		host string
		port int
		says []string
	}{
		"not allowed": {bind(syscall.EACCES), "", 0,
			[]string{"port 25", "`AmbientCapabilities=CAP_NET_BIND_SERVICE`", "`mail.port: 2525`", "docs/guides/deployment.md"}},
		"taken":              {bind(syscall.EADDRINUSE), "", 0, []string{"Another program has port 25", "`mail.host`"}},
		"no such address":    {bind(syscall.EADDRNOTAVAIL), "198.51.100.7", 2525, []string{"198.51.100.7"}},
		"not a matter of 25": {bind(syscall.EACCES), "", 2525, []string{"Port 2525", "permission denied"}},
		"something else":     {bind(syscall.EMFILE), "", 0, []string{"Port 25", "too many open files"}},
	} {
		e := emailNode(coordmem.NewFleet(), "node-a", nil)
		e.boot.Mail.Host, e.boot.Mail.Port = tc.host, tc.port
		got := e.portShut(tc.err)
		if got.Answer != coord.MailNo || len(got.Said) > coord.MaxMailSaidBytes || !strings.HasSuffix(got.Said, ".") {
			t.Errorf("%s: %+v", name, got)
		}
		for _, want := range tc.says {
			if !strings.Contains(got.Said, want) {
				t.Errorf("%s: it doesn't say %q: %s", name, want, got.Said)
			}
		}
	}
}

// THE GUIDE'S LINE FOR THE FIREWALL LEADS ON WHAT COMES TO THIS SERVER, and nothing that passes through it:
// what agents' containers send to another mail server would find Crewlet answering, which looks as if
// they got out, and shuts the door.
//
// Mutation: lead on whatever goes to port 25.
func TestTheGuidesLineLeadsOnOnlyWhatComesToTheServer(t *testing.T) {
	t.Parallel()
	guide, err := os.ReadFile(filepath.Join(sourcetree.Root(t), "docs", "guides", "deployment.md"))
	if err != nil {
		t.Fatal(err)
	}
	const line = "prerouting fib daddr type local tcp dport 25 redirect to :2525'"
	if strings.Count(string(guide), line) != 1 || strings.Count(string(guide), "redirect to :") != 1 {
		t.Errorf("the guide leads port 25 to another one by something else than %q", line)
	}
}

// WHOEVER COMES WHILE THE NODE GOES DOWN HEARS "LATER", from the drain's first moment until the node is
// gone: silence, or a port that nobody has, reads like a server that has moved away. Then the port
// shuts, and nothing of email is left.
//
// Mutations, each red: shut the port as the drain begins, take somebody in while it lasts, or leave
// the port open behind the node.
func TestADrainSaysLater(t *testing.T) {
	t.Parallel()
	r := newPortRig(t, "builds")
	r.mu.Lock()
	r.from = mailTwo // so that only the drain keeps them out
	r.mu.Unlock()
	r.e.shuttingDown.Store(true)
	if got := r.hears(); got != comesLater {
		t.Errorf("in the drain's first moment whoever connects hears %q", got)
	}
	<-r.e.leaveEmail()
	for range 3 {
		if got := r.hears(); got != comesLater || r.isShut() {
			t.Errorf("once email has left, and the node hasn't, whoever connects hears %q", got)
		}
	}
	if got := r.counted(); got[door.Closed] != 4 || len(got) != 1 {
		t.Errorf("four who came in a drain are counted as %v", got)
	}
	r.e.stopEmail()
	if !r.isShut() || r.e.email.entrance.at != nil {
		t.Error("the node is gone, and its port is open")
	}
}

// A PORT THAT CAN'T TAKE A CONNECTION RESTS before it tries again, twice as long each time and a second at
// most, so that a machine in trouble isn't kept busy by it as well. One that it takes ends that.
//
// Mutations, each red: try again at once; rest longer and longer; go on from the last rest after one was
// taken; give up at an error.
func TestAPortThatCantTakeAConnectionRests(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l := &emailListener{shut: make(chan struct{})}
		began, taken := time.Now(), 0
		var tries []time.Duration
		l.take(t.Context(), func() (*net.TCPConn, error) {
			tries = append(tries, time.Since(began)/time.Millisecond)
			switch len(tries) {
			case 10:
				return &net.TCPConn{}, nil
			case 12:
				return nil, net.ErrClosed
			}
			return nil, os.NewSyscallError("accept4", syscall.EMFILE)
		}, func(*net.TCPConn) { taken++ })
		l.talks.Wait()
		if want := []time.Duration{0, 5, 15, 35, 75, 155, 315, 635, 1275, 2275, 2275, 2280}; !slices.Equal(tries, want) || taken != 1 {
			t.Errorf("it took %d, and tried after so many milliseconds: %d, want %d", taken, tries, want)
		}
	})
}

// A PORT THAT NOBODY WAITS AT ANY MORE IS TAKEN UP AGAIN at the next round, after its loop broke off: whoever
// connected meanwhile is still in the kernel's line, and is heard.
//
// Mutation: leave a port alone that is open.
func TestAPortWhoseLoopBrokeOffIsTakenUp(t *testing.T) {
	t.Parallel()
	e := emailNode(coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))
	e.boot.Mail.TrustedProxies = []string{"127.0.0.1"}
	e.adoptEmailStop(t.Context(), nil)
	e.adoptCompanyHold(t.Context(), nil)
	e.email.server.state = coord.MailOpen
	socket, err := listenAt(t.Context(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	over := make(chan struct{})
	close(over)
	e.email.entrance.at = &emailListener{socket: socket, shut: make(chan struct{}), over: over, door: door.New(e.emailDoorOptions(newSharedBook()))}
	defer e.closeEmailProcesses()
	defer e.shutEmailPort()
	if err := e.openEmailPort(t.Context(), t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := (&portRig{T: t, e: e, sockets: []*net.TCPListener{socket}}).hears(); got != comesUnnamed {
		t.Errorf("whoever connects hears %q", got)
	}
}

// THE LAST WORD IS WAITED FOR: email has left only once each talk is over, and the port is shut only once
// whoever came too late has been told, since the engine ends right behind that what both still need.
//
// Mutations, each red: leave out either of the two waits.
func TestTheLastWordIsWaitedFor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := emailNode(coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))
		over := make(chan struct{})
		close(over)
		l := &emailListener{shut: make(chan struct{}), over: over, door: door.New(e.emailDoorOptions(newSharedBook()))}
		e.email.entrance.at = l
		e.shuttingDown.Store(true) // so that the port stays open behind email
		for _, end := range []struct {
			what string
			ends func()
		}{{"email", e.leaveEmailPort}, {"the port", e.shutEmailPort}} {
			told, ended := make(chan struct{}), make(chan struct{})
			l.begin(func() { <-told })
			go func() { defer close(ended); end.ends() }()
			synctest.Wait()
			select {
			case <-ended:
				t.Errorf("%s has ended before the last word", end.what)
			default:
			}
			close(told)
			<-ended
		}
	})
}

// THE METRICS SAY WHETHER THE DOOR IS OPEN, 1 or 0, and nothing of a server that has no email.
//
// Mutation: leave the last figure standing once email is off.
func TestTheMetricsSayWhetherTheDoorIsOpen(t *testing.T) {
	t.Parallel()
	r := newPortRig(t, "builds")
	gauge := func() string {
		for _, s := range r.seen.Read() {
			if s.Name == metrics.EmailDoorOpen {
				return fmt.Sprint(s.Value)
			}
		}
		return "none"
	}
	if got := gauge(); got != "1" {
		t.Errorf("of an open door they say %s", got)
	}
	r.e.foundEmailTest(t.Context(), "builds", coord.MailTest{Answer: coord.MailNo})
	if got := gauge(); got != "0" {
		t.Errorf("of a shut door they say %s", got)
	}
	r.e.adoptEmailStop(t.Context(), &coord.EmailStop{By: "jane-doe"})
	waitFor(t, "the metrics to say nothing of a stopped server", func() bool { return gauge() == "none" })
}

// WHAT CHECKS AN EMAIL IS SIGNED IN ON THE MAIL SERVERS, and nobody is told that a sign-in is missing
// on a server that never asks that model. The company's other helpers stay with whatever serves
// the API.
//
// Mutation: ask for the checks' sign-in where the API is served, or for the others' at a mail server.
func TestTheChecksSignInIsJudgedOnTheMailServersAlone(t *testing.T) {
	t.Parallel()
	doc := strings.Replace(emailDoc, "  sandbox:\n", "    asks: {model: haiku}\n  sandbox:\n", 1) + "assistant: {model: asks}\n"
	c := emailCompany(t, doc)
	for name, want := range map[string][]string{"mail": {"big", "other"}, "ingress": {"asks"}, "workers": nil} {
		roles, err := placement.ParseRoles([]string{name, "data"})
		if err != nil {
			t.Fatal(err)
		}
		nodes := map[string]placement.NodeProfile{"node-a": {ID: "node-a", Roles: roles}}
		got := slices.Sorted(maps.Keys(entriesRun(c, nodes, placement.Plan{})["node-a"]))
		if !slices.Equal(got, want) {
			t.Errorf("a server of `%s` needs the sign-ins of %q, want %q", name, got, want)
		}
	}
}

// doorReading is what e tells an operator of the email that doesn't come.
func doorReading(t *testing.T, e *Engine) statelog.Reading {
	t.Helper()
	var out statelog.Reading
	e.emailDoorReading(t.Context(), &out)
	return out
}

// ANOTHER SERVER'S NAME IS NO ALARM: one that `email.server_name` doesn't point to says nothing while
// the one that it points to takes email, or is there to say itself what keeps it from it, behind a shut
// door or an open one: what this one would say is to change a DNS entry that is right. Once the other one is
// gone nobody takes email, and this one says it, with what its own tests say. A store that can't be read
// for a moment ends no alarm, and begins none, here or beside the one that says it. THE OTHER WAY ROUND the
// one that the name leads to counts for no email what an open door has that the name has left.
//
// Mutations, each red: tell of every shut door; stay silent whatever the others do; count the other one only
// while its door is shut, or for its open door alone; forget since when where the others can't be read, or that
// one of them says it, or begin there.
func TestAnotherServersNameIsNoAlarm(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := readyEmailNode(t, coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))
		elsewhere := coord.MailTest{Name: emailAddressTest, Answer: coord.MailNo, Said: "The name points to another server."}
		e.email.tests = []emailTest{{name: emailAddressTest, where: emailWhereServer}}
		e.email.server.state = coord.MailShut
		e.email.server.found = map[string]emailFound{emailAddressTest: {of: e.Company(), MailTest: elsewhere}}
		gone, cancel := context.WithCancel(t.Context())
		cancel()
		blind := func() (out statelog.Reading) { // with a store that can't be read
			e.emailDoorReading(gone, &out)
			return out
		}
		silent := func(other coord.MailState, its ...coord.MailTest) {
			t.Helper()
			its = append(its, coord.MailTest{Name: emailAddressTest, Answer: coord.MailYes})
			for range 20 {
				fleetOf(t, e, map[string]*coord.NodeStatusRecord{"node-b": {Mail: &coord.MailStatus{Carries: 1, State: other, Tests: its}}})
				if got := doorReading(t, e); got.EmailShutFor > statelog.EmailNotTakenAlarm {
					t.Fatalf("beside a server whose door is %s, and whose tests are %+v, this one tells an operator %+v", other, its, got)
				}
				time.Sleep(time.Minute / 2) // within the presence of the other one
			}
			if got := blind(); got.EmailShutFor != 0 || got.EmailShutWhy != "" {
				t.Errorf("with a store that can't be read, beside a server whose door is %s, this one says %+v", other, got)
			}
		}
		silent(coord.MailOpen)
		silent(coord.MailShut)
		silent(coord.MailOpen, coord.MailTest{Name: emailModelTest, Answer: coord.MailNo, Said: "Nothing signs it in."})

		time.Sleep(2 * time.Minute) // The other one is gone.
		got := doorReading(t, e)
		if got.EmailShutWhy != elsewhere.Said {
			t.Errorf("with no other server left it says %q", got.EmailShutWhy)
		}
		since := got.EmailShutFor
		time.Sleep(10 * time.Minute)
		if got := doorReading(t, e); got.EmailShutFor != since+10*time.Minute {
			t.Errorf("ten minutes later nobody took email for %v, after %v", got.EmailShutFor, since)
		}
		if got := blind(); got.EmailShutFor != since+10*time.Minute {
			t.Errorf("with a store that can't be read the alarm says %v", got.EmailShutFor)
		}
		e.adoptEmailStop(t.Context(), &coord.EmailStop{By: "jane-doe"})
		if got := doorReading(t, e); got.EmailShutFor != 0 || got.EmailShutWhy != "" {
			t.Errorf("once somebody has stopped email the alarm says %+v", got)
		}
		e.adoptEmailStop(t.Context(), nil)
		for range 2 {
			if got := blind(); got.EmailShutFor != 0 {
				t.Errorf("a store that can't be read begins an alarm of %v", got.EmailShutFor)
			}
			time.Sleep(time.Minute)
		}

		const taken = "Another program has the port."
		e.email.tests = append(e.email.tests, emailTest{name: emailPortTest})
		e.email.server.found = map[string]emailFound{
			emailAddressTest: {of: e.Company(), MailTest: coord.MailTest{Name: emailAddressTest, Answer: coord.MailYes}},
			emailPortTest:    {of: e.Company(), MailTest: coord.MailTest{Name: emailPortTest, Answer: coord.MailNo, Said: taken}}}
		for range 20 {
			fleetOf(t, e, map[string]*coord.NodeStatusRecord{"node-b": {Mail: &coord.MailStatus{Carries: 1, State: coord.MailOpen, Works: true,
				Tests: []coord.MailTest{elsewhere}}}})
			got = doorReading(t, e)
			time.Sleep(time.Minute / 2)
		}
		if got.EmailShutFor <= statelog.EmailNotTakenAlarm || got.EmailShutWhy != taken {
			t.Errorf("ten minutes beside a door that is open though the name has left it this one says %q for %v", got.EmailShutWhy, got.EmailShutFor)
		}
	})
}

// AN OPEN DOOR IS NOT ENOUGH TO TAKE EMAIL: while one of the two checking models can't be asked, no email
// has a place any more, or no DNS server answers, everybody is told to come again, and where the name leads
// elsewhere nobody comes. An operator hears of each as of a shut door, with what that test says. It is no
// alarm while another server takes email, nor is a no that holds back sending alone. "CAN'T TELL" KEEPS
// NOTHING OUT, but where it is that no DNS server answers: then none comes in from that moment on, here and at
// the other server.
//
// Mutations, each red: go by the door alone, here or at the other server; leave out one of the five; count
// every test's no, or its "can't tell"; wait for the no where no DNS server answers; say what else this
// server lacks.
func TestAnOpenDoorThatTakesNoEmailIsAnAlarm(t *testing.T) {
	t.Parallel()
	all := []string{emailModelTest, emailSecondModelTest, emailRoomTest, emailNamesTest, emailAddressTest}
	for _, test := range all {
		t.Run(test, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e := readyEmailNode(t, coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))
				e.email.server.state, e.email.server.found = coord.MailOpen, map[string]emailFound{}
				finds := func(name string, answer coord.MailAnswer, said string) {
					e.email.server.found[name] = emailFound{of: e.Company(), MailTest: coord.MailTest{Name: name, Answer: answer, Said: said}}
				}
				for _, name := range all {
					finds(name, coord.MailYes, "All is well.")
				}
				finds("dns", coord.MailNo, "An entry is missing.")
				tells := func(when string, since time.Duration, why string) {
					t.Helper()
					if got := doorReading(t, e); got.EmailShutFor != since || got.EmailShutWhy != why {
						t.Errorf("%s an operator is told %q for %v, want %q for %v", when, got.EmailShutWhy, got.EmailShutFor, why, since)
					}
				}
				other := func(answer coord.MailAnswer) {
					fleetOf(t, e, map[string]*coord.NodeStatusRecord{"node-b": {Mail: &coord.MailStatus{Carries: 1, State: coord.MailOpen,
						Tests: []coord.MailTest{{Name: test, Answer: answer}}}}})
				}
				tells("while all is well", 0, "")
				finds(test, coord.MailCantTell, "Nobody answers.")
				why, since := "", time.Duration(0)
				if test == emailNamesTest {
					why, since = "Nobody answers.", time.Minute
				}
				tells("as it can't tell", 0, why)
				time.Sleep(time.Minute)
				other(coord.MailCantTell)
				tells("a minute later, beside a server that can't either,", since, why)
				finds(test, coord.MailYes, "All is well.")
				tells("once it can", 0, "")
				time.Sleep(2 * time.Minute) // The other one is gone.
				finds(test, coord.MailNo, "It is at its limit.")
				tells("as it says no", 0, "It is at its limit.")
				time.Sleep(10 * time.Minute)
				other(coord.MailNo)
				tells("ten minutes later, beside a server that is no better,", 10*time.Minute, "It is at its limit.")
				if other(coord.MailYes); test == emailAddressTest {
					why = "" // what keeps email out would be the other one's to say
				} else {
					why = "It is at its limit."
				}
				tells("beside a server that takes email", 0, why)
				finds(test, coord.MailYes, "All is well.")
				tells("once it says yes again", 0, "")
			})
		})
	}
}

// WHERE NO SERVER IS LEFT THAT HAS THE ROLE THE OTHERS SAY SO, each that holds the company's records, with
// what to do: nobody else could, and email is on. While one runs that has it they say nothing, since
// that one says itself what keeps email out.
//
// Mutations, each red: leave it to the mail servers; go by whether the other one's door is open; count
// a server without the role; begin or end it where the others can't be read.
func TestWithoutAMailServerTheOthersSaySo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		roles := func(names ...string) placement.RoleSet {
			set, err := placement.ParseRoles(names)
			if err != nil {
				t.Fatal(err)
			}
			return set
		}
		e := readyEmailNode(t, coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))
		e.profile = placement.NodeProfile{ID: "node-a", Roles: roles("data", "ingress", "seats", "workers")}
		runs := func(node string, has placement.RoleSet) { // for a minute
			lease, _, err := e.backends.Coord.TryAcquire(t.Context(), coord.NodeResource(node), coord.AcquireOptions{
				Owner: node + ":1", TTL: time.Minute, Meta: placement.NodeProfile{ID: node, Roles: has}.Meta()})
			if err != nil || lease == nil {
				t.Fatalf("claim the presence of %s: %v", node, err)
			}
		}
		gone, cancel := context.WithCancel(t.Context())
		cancel()
		shutFor := func(ctx context.Context) time.Duration {
			var out statelog.Reading
			e.emailDoorReading(ctx, &out)
			if says := strings.Contains(out.EmailShutWhy, "`mail` to `node.roles`"); !says || out.EmailLockOpen != "" || out.EmailHidden != 0 {
				t.Errorf("a server without the role says %+v", out)
			}
			return out.EmailShutFor
		}
		for range 20 { // The mail server says nothing yet, and so not that its door is open.
			runs("node-b", roles("data", "mail"))
			if got := max(shutFor(t.Context()), shutFor(gone)); got != 0 {
				t.Fatalf("while a mail server runs, the others say for %v that there is none", got)
			}
			time.Sleep(time.Minute / 2)
		}
		time.Sleep(time.Minute) // The mail server is gone.
		shutFor(t.Context())
		for range 20 {
			runs("node-c", roles("data", "seats"))
			time.Sleep(time.Minute / 2)
		}
		if got, blind := shutFor(t.Context()), shutFor(gone); got != 10*time.Minute || blind != got {
			t.Errorf("ten minutes after the last mail server the others say so for %v, and for %v while they can't read", got, blind)
		}
		runs("node-b", roles("data", "mail"))
		if got := shutFor(t.Context()); got != 0 {
			t.Errorf("once one runs again the others say for %v that there is none", got)
		}
	})
}

// A SERVER THAT TAKES ON NO WORK SHUTS ITS DOOR, so that everybody who asks how it stands hears what
// whoever connects does: the other servers, the metrics and an operator. It opens again once the
// server runs the settings that the others run.
//
// Mutations, each red: say yes to any; have the no of `settings` shut nothing.
func TestAServerThatTakesOnNoWorkShutsItsDoor(t *testing.T) {
	t.Parallel()
	r := newPortRig(t, "settings")
	settings := r.e.emailTests()[0]
	settings.run = r.e.testEmailSettings
	r.e.SetAdmits(func() bool { return false })
	r.e.askEmailTest(t.Context(), settings)
	if got := r.e.mailStatus(); got.State != coord.MailShut || !strings.Contains(emailShutWhy(got.Tests), "newest settings") {
		t.Errorf("of a server that takes on no work the others read %+v", got)
	}
	if got := doorReading(t, r.e); !strings.Contains(got.EmailShutWhy, "under Settings, Nodes") {
		t.Errorf("an operator hears %+v", got)
	}
	waitFor(t, "the port to shut", r.isShut)
	r.e.SetAdmits(func() bool { return true })
	r.e.askEmailTest(t.Context(), settings)
	r.opened(2)
}

// A SERVER THAT CAN'T TELL WHO COMES SAYS SO, on its test and to an operator: whoever comes is turned away, and
// nothing else looks wrong. Each way to hide them has words of its own, since each is mended elsewhere.
//
// Whoever began to bring an email from the internet ends it for a day, so somebody of the company's own who
// tries the port raises nothing, and neither does a stranger with a line of his own. One who found no
// place shows nothing: ten who say nothing are enough for that. A load balancer of the settings ends it
// only by saying whom it brings, since others may come another way, and it ends an hour after the last.
//
// Mutations, each red: count from the last one, or whoever came from outside too; let it stand for
// good; say it only to one of the two; take the one for the other; have one without a place end it, or
// one who came another way; say it of the first without a line; let a line that is there end nothing.
func TestAServerThatCantTellWhoComesSaysSo(t *testing.T) {
	t.Parallel()
	const inside, unnamed, unlisted = "address inside a network", "turn the PROXY protocol on there", "add its address there"
	synctest.Test(t, func(t *testing.T) {
		e := readyEmailNode(t, coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))
		e.email.server.state = coord.MailOpen
		e.email.entrance.at = &emailListener{door: door.New(e.emailDoorOptions(newSharedBook()))} // open, so that its test tries no port
		says := func(what string, clients int, since time.Duration, why string) {
			t.Helper()
			got, test := doorReading(t, e), e.testEmailPort(t.Context())
			if got.EmailHidden != clients || got.EmailHiddenFor != since || got.EmailShutFor != 0 {
				t.Errorf("%s: an operator is told of %d for %v, want %d for %v", what, got.EmailHidden, got.EmailHiddenFor, clients, since)
			}
			for _, words := range []string{inside, unnamed, unlisted} {
				if strings.Contains(got.EmailHiddenWhy, words) != (words == why) || strings.Contains(test.Said, words) != (words == why) {
					t.Errorf("%s: an operator is told %q and the test says %q, want %q in each", what, got.EmailHiddenWhy, test.Said, why)
				}
			}
			if at := time.Now().Add(-since).UTC().Format("Since 15:04 on 2 January UTC"); strings.Contains(test.Said, at) != (clients > 0) ||
				test.Answer != coord.MailYes || len(test.Said) > coord.MaxMailSaidBytes {
				t.Errorf("%s: the test says %+v, want %q in it", what, test, at)
			}
		}
		comes := func(who ...door.Outcome) {
			for _, o := range who {
				e.countEmailAtDoor(o)
			}
		}
		says("before anybody came", 0, 0, "")
		comes(door.PrivateClient)
		time.Sleep(10 * time.Minute)
		comes(door.PrivateClient)
		says("two from inside a network", 2, 10*time.Minute, inside)
		time.Sleep(emailHiddenCounts + time.Second)
		says("an hour after the last", 0, 0, "")
		comes(door.PrivateClient, door.Closed, door.Accepted)
		says("and one more", 3, 70*time.Minute+time.Second, inside)
		comes(door.NetworkBusy, door.Busy, door.Silent)
		says("once others found no place", 3, 70*time.Minute+time.Second, inside)
		comes(door.NoProxyLine, door.NoProxyLine)
		says("and two came without their line", 3, 70*time.Minute+time.Second, inside)
		comes(door.Open, door.PrivateClient)
		says("once somebody came from the internet", 0, 0, "")
		comes(door.NoProxyLine)
		says("a load balancer that has stopped saying whom it brings", 3, 0, unnamed)
		comes(door.Open)
		says("and somebody who came another way", 3, 0, unnamed)
		e.email.told.named()
		comes(door.NoProxyLine, door.NoProxyLine)
		says("two behind one that was named", 0, 0, "")
		comes(door.UnlistedProxy, door.UnlistedProxy, door.UnlistedProxy)
		says("three lines that nobody asked for, where this server sees who comes", 0, 0, "")
		comes(door.PrivateClient)
		time.Sleep(emailMetCounts)
		comes(door.PrivateClient)
		says("a day later", 2, emailMetCounts, inside)
		comes(door.UnlistedProxy)
		says("and one more with a line of his own", 4, emailMetCounts, unlisted)
	})
}

// WHAT KEEPS THE DOOR SHUT IS TOLD BY THE FIRST TEST THAT SAYS NO, and by one that can't tell only
// where none does, with how many there are beside it.
//
// Mutation: tell the first that isn't a yes.
func TestAnOperatorHearsWhatKeepsTheDoorShut(t *testing.T) {
	t.Parallel()
	yes, silent := coord.MailTest{Answer: coord.MailYes, Said: "Fine."}, coord.MailTest{Answer: coord.MailCantTell, Said: "Who knows."}
	no := func(said string) coord.MailTest { return coord.MailTest{Answer: coord.MailNo, Said: said} }
	for want, tests := range map[string][]coord.MailTest{
		"Taken.":     {yes, silent, no("Taken.")},
		"Who knows.": {yes, silent},
		"Taken. That is the first of 2 tests that keep this server from it.": {silent, no("Taken."), no("Full.")},
		"This server's tests haven't answered yet.":                          nil,
	} {
		if got := emailShutWhy(tests); got != want {
			t.Errorf("of %+v an operator hears %q, want %q", tests, got, want)
		}
	}
}
