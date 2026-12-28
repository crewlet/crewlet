package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"sort"
	"strings"
	"syscall"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email/mailserver"
	"github.com/crewlet/crewlet/internal/nodebudget"
	"github.com/crewlet/crewlet/internal/nodememory"
	"github.com/crewlet/crewlet/internal/walled"
)

// WHAT A MAIL SERVER NEEDS OF THE MACHINE IT RUNS ON, a test for each: that it may listen at its port
// (`port`), that the processes which open emails are locked in there and get their work done
// (`lock`), and that there is memory for them (`memory`) and a place for the emails (`room`).
//
// Two of them can stop being so in the middle of the work, and don't wait to be asked then: a port
// that can't be opened, and a lock that a process got past ([Engine.foundEmailTest]).

const (
	emailPortTest = "port"
	emailLockTest = "lock"
)

// testEmailPort is the test `port`: whether this server listens for other mail servers, or could.
func (e *Engine) testEmailPort(ctx context.Context) coord.MailTest {
	p := &e.email.entrance
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.at == nil {
		socket, err := e.listenForEmail(ctx)
		if err != nil {
			return e.portShut(err)
		}
		_ = socket.Close()
	}
	port := e.boot.Mail.ListensOn()
	said := fmt.Sprintf("Crewlet can listen for other mail servers at port %d of this server.", port)
	if port != config.DefaultMailPort {
		said += fmt.Sprintf(" They come to port %d and no other, so its firewall has to lead them on from there.", config.DefaultMailPort)
	}
	switch hidden, _, unnamed := e.email.told.hides(); {
	case hidden > 0 && unnamed:
		said += " So far everybody who connected was turned away: a load balancer of `mail.trusted_proxies` brings them and doesn't say " +
			"whose connection it is. Turn the PROXY protocol on there."
	case hidden > 0:
		said += " So far everybody who connected came from an address inside a network, and was turned away: a load balancer " +
			"or a router in front of this server that hides who comes keeps every email out."
	}
	return coord.MailTest{Answer: coord.MailYes, Said: said}
}

// portShut is the no of the test `port`, for what kept the port from being opened.
func (e *Engine) portShut(err error) coord.MailTest {
	port := e.boot.Mail.ListensOn()
	switch {
	case errors.Is(err, fs.ErrPermission) && port < firstFreePort:
		return refuses("Crewlet may not open port %d: Linux lets only root open one below %d. Give it that right in its systemd unit, with "+
			"`AmbientCapabilities=CAP_NET_BIND_SERVICE`, or set `mail.port: 2525` in this server's own settings and have its firewall lead "+
			"port 25 there. docs/guides/deployment.md shows both.", port, firstFreePort)
	case errors.Is(err, syscall.EADDRINUSE):
		return refuses("Another program has port %d on this server, often the mail program that came with the system. Stop it, or, where it "+
			"listens at 127.0.0.1 alone, name this server's public address as `mail.host` in this server's own settings.", port)
	case errors.Is(err, syscall.EADDRNOTAVAIL):
		return refuses("`mail.host` in this server's own settings is %s, and this server has no such address.", e.boot.Mail.Host)
	}
	return refuses("Port %d of this server can't be opened: %v.", port, err)
}

// firstFreePort is the lowest port that a program may open without a right of its own, where nobody
// changed that (net.ipv4.ip_unprivileged_port_start).
const firstFreePort = 1024

// testEmailLock is the test `lock`: whether an email of Crewlet's own is taken, proven and read here, in
// processes that can reach nothing.
func (e *Engine) testEmailLock(ctx context.Context) coord.MailTest {
	return e.emailLockSays(e.emailProcesses().Try(ctx))
}

// emailNotHeld is told of a process that got past the lock as it was to work on an email, or to talk.
func (e *Engine) emailNotHeld(err error) {
	e.foundEmailTest(context.Background(), emailLockTest, e.emailLockSays(err))
}

// emailLockSays is what the test `lock` says of err. WHAT GOT PAST THE LOCK STANDS until a trial shows
// that it holds, for whoever hears of it: one that came to no end shows nothing.
func (e *Engine) emailLockSays(err error) coord.MailTest {
	switch {
	case err == nil:
		e.email.told.gotPast("")
		return coord.MailTest{Answer: coord.MailYes, Said: "An email of Crewlet's own was taken, proven and read here, in processes that " +
			"reach no file, no other program and nobody on the network."}
	case errors.Is(err, walled.ErrNotHeld):
		past := e.onItsMachine(behind(err, walled.ErrNotHeld))
		e.email.told.gotPast(past)
		return refuses("A process that opens emails got past its lock on this server: %s. None is opened here until the lock holds: upgrade "+
			"this server's Linux, or have another server take the email.", past)
	case errors.Is(err, walled.ErrNoLock):
		return refuses("The processes that open emails can't be locked in here: %s. Agents' email runs on a Linux server, and on Kubernetes.",
			e.onItsMachine(behind(err, walled.ErrNoLock)))
	case errors.Is(err, mailserver.ErrNoRoom):
		return coord.MailTest{Answer: coord.MailCantTell, Said: "Whether emails are opened safely here can't be tried while the disk has no " +
			"room for one, which the test `room` is about."}
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return coord.MailTest{Answer: coord.MailCantTell, Said: "A trial with an email of Crewlet's own didn't end within a minute. This server " +
			"is most likely busy with something else, and tries again."}
	}
	return refuses("This server can't take and open an email, as a trial with one of Crewlet's own showed: %v.", err)
}

// onItsMachine is what is wrong with this server's Linux, with whose that is in a cluster: a pod has its
// machine's, and the next one may be on another.
func (e *Engine) onItsMachine(wrong string) string {
	if on := e.emailOutside().machine; on != "" {
		return wrong + ", on the Kubernetes node " + on
	}
	return wrong
}

// behind is what err says behind the words of what it is.
func behind(err, is error) string {
	_, why, _ := strings.Cut(err.Error(), is.Error()+": ")
	return why
}

// testEmailRoom is the test `room`: whether an email has a place, on this server's disk while it comes
// in, and among the company's files for as long as it is kept. NO ROOM SHUTS NO OPEN DOOR, since each
// email that doesn't fit hears "later" by itself.
func (e *Engine) testEmailRoom(ctx context.Context) coord.MailTest {
	unread := func(err error) coord.MailTest {
		return coord.MailTest{Answer: coord.MailCantTell, Said: fmt.Sprintf("How much room there is for emails can't be read: %v.", err)}
	}
	switch err := e.emailProcesses().Room(); {
	case errors.Is(err, mailserver.ErrNoRoom):
		return refuses("This server's disk has no room for an email: %s. Make room on it.", behind(err, mailserver.ErrNoRoom))
	case err != nil:
		return unread(err)
	}
	rows, err := e.emailRows()
	if err != nil {
		return unread(err)
	}
	taken, err := rows.Space(ctx)
	if err != nil {
		return unread(err)
	}
	may, err := e.roomForEmail(ctx)
	if err != nil {
		return unread(err)
	}
	if taken.All >= may {
		return refuses("The files of agents' emails take all of the %s that they may, a part of the company's file storage. Give that more "+
			"room, or delete emails: docs/concepts/email.md says how.", inGiB(may, math.Floor))
	}
	return coord.MailTest{Answer: coord.MailYes, Said: fmt.Sprintf("There is room for emails on this server's disk, and in the company's "+
		"file storage, where they take %s of the %s that they may.", inGiB(taken.All, math.Ceil), inGiB(may, math.Floor))}
}

// WHAT EMAIL MAY TAKE OF THE MEMORY is a line of the node's (internal/nodebudget, "Its agents' email"):
// the processes that open emails run beside the engine, and so do the programs of the models that
// check them. A server without room for it takes no email, since the next heavy one would end an
// agent's run there, or the engine.

// emailLine is what this node keeps of its memory for the email of c's agents, 0 where it is none
// of c's mail servers.
func (e *Engine) emailLine(c *config.Company) int64 {
	if !e.mailServer() || !c.EmailOn() {
		return 0
	}
	return nodebudget.EmailLine(c)
}

// emailFits is whether a node of bytes holds n, its line for email among it, beside what it can't
// do without: the floors that it starts by, and the engine's own share, which nothing holds a
// node to that has neither Gitlet nor boxes.
func (e *Engine) emailFits(boot *config.Bootstrap, n nodebudget.Node, bytes int64, gitlet bool) bool {
	return e.floorsOn(boot, n, nodememory.Memory{Bytes: bytes}, gitlet) == nil && (gitlet || n.Holds(bytes))
}

// testEmailMemory is the test `memory`: whether this node has room for what email may take.
//
// OF THE MEMORY IT HAS NOW AND THE SETTINGS IT RUNS NOW, and not of the line that it kept at its
// start: a container is given more in place, and a model gets more slots with a revision. The
// programs of modules and Ask Crewlet's box give way to email, as they do at a start.
func (e *Engine) testEmailMemory(context.Context) coord.MailTest {
	has, err := e.readMemory()
	if err != nil {
		return coord.MailTest{Answer: coord.MailCantTell, Said: fmt.Sprintf("How much memory this server has can't be read: %v.", err)}
	}
	c := e.Company().Config
	n, gitlet := e.budgetNode(e.boot), e.hostsGit(builtFrom(c))
	n.Runs, n.Programs, n.Assistant, n.Email = c.HostRuns(), false, false, e.emailLine(c)
	fits := func(bytes int64) bool { return e.emailFits(e.boot, n, bytes, gitlet) }
	atOnce, _ := nodebudget.EmailChecks(c)
	if !fits(has.Bytes) {
		levers := fmt.Sprintf("Give it more, lower `max_concurrent` of the models that check email (they check up to %d at once), "+
			"or have another server take the email", atOnce)
		return refuses("Email may take up to %s of memory here, and beside what else this server does it needs at least %s in all. "+
			"It has %s. %s.", inGiB(n.Email, math.Ceil), inGiB(leastMemory(has.Bytes, fits), math.Ceil),
			inGiB(has.Bytes, math.Floor), levers)
	}
	said := fmt.Sprintf("This server has room for the %s of memory that email may take.", inGiB(n.Email, math.Ceil))
	if held := e.companyWork.Load(); held == nil || held.email < n.Email {
		said += " It keeps that much free from its next start on."
	}
	return coord.MailTest{Answer: coord.MailYes, Said: said}
}

// leastMemory is the least of a node's memory that fits, to the MiB, where has does not. Nothing
// larger than mostMemory is asked about: what does not fit there wants something else than memory.
func leastMemory(has int64, fits func(bytes int64) bool) int64 {
	const mostMemory = 1 << 42 // 4 TiB
	below, enough := has>>20, max(1, has>>20)
	for !fits(enough<<20) && enough<<20 < mostMemory {
		below, enough = enough, 2*enough
	}
	return (below + int64(sort.Search(int(enough-below), func(more int) bool { return fits((below + int64(more)) << 20) }))) << 20
}

// inGiB is a size in GiB to the tenth. What is needed is rounded up and what there is down, so
// that nobody who goes by the two finds a tenth missing.
func inGiB(bytes int64, round func(float64) float64) string {
	return fmt.Sprintf("%.1f GiB", round(float64(bytes)/(1<<30)*10)/10)
}
