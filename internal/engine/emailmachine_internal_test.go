package engine

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/nodebudget"
	"github.com/crewlet/crewlet/internal/nodememory"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// sizedNode is a node of roles, every one where there are none, that has mib of memory and runs c.
func sizedNode(mib int, c *Company, roles ...string) *Engine {
	boot := &config.Bootstrap{}
	boot.Node.Roles = roles
	e := &Engine{boot: boot, profile: boot.Profile(""), cores: 2, gitCores: 2, gitMemory: func() (nodememory.Memory, error) {
		return nodememory.Memory{Bytes: int64(mib) << 20}, nil
	}}
	e.epoch.current.Store(c)
	return e
}

// EMAIL NEVER KEEPS A NODE FROM STARTING, nor from taking a revision on: where its memory holds
// no line for email beside what it can't do without, it keeps none and is no larger than it was.
//
// Mutations, each red: hold a node to email's line; judge a revision's runs beside the line.
func TestEmailNeverKeepsANodeFromStarting(t *testing.T) {
	t.Parallel()
	c := emailCompany(t, emailDoc)
	starts := func(e *Engine, mib int) error {
		return e.floorsOn(e.boot, e.budgetNode(e.boot), nodememory.Memory{Bytes: int64(mib) << 20}, false)
	}
	without := &config.Company{}
	least := sort.Search(64<<10, func(mib int) bool {
		e := sizedNode(mib, nil)
		e.companyWork.Store(&companyWork{runs: c.Config.HostRuns()})
		return starts(e, mib) == nil
	})
	if least < 1<<10 {
		t.Fatalf("the premise: a node with this company's runs starts from %d MiB", least)
	}
	line := int(nodebudget.EmailLine(c.Config) >> 20)
	for mib, keeps := range map[int]bool{least: false, least + line/2: false, least + line + 1<<10: true} {
		e := sizedNode(mib, nil)
		e.holdCompanyWork(e.boot, c.Config)
		if err := starts(e, mib); err != nil || (e.budgetNode(e.boot).Email > 0) != keeps {
			t.Errorf("at %d MiB, %d past the least, it keeps %d for email: want one %v; its start says %v", mib, mib-least,
				e.budgetNode(e.boot).Email, keeps, err)
		}
	}
	for name, e := range map[string]*Engine{
		"a company without email":     sizedNode(64<<10, nil),
		"a node without the role":     sizedNode(64<<10, nil, "data", "ingress", "seats", "workers"),
		"a node that holds no record": sizedNode(64<<10, nil, "seats"),
	} {
		cfg := c.Config
		if name == "a company without email" {
			cfg = without
		}
		if e.holdCompanyWork(e.boot, cfg); e.budgetNode(e.boot).Email != 0 {
			t.Errorf("%s keeps %d for email", name, e.budgetNode(e.boot).Email)
		}
	}

	// The first revision with email comes to a node that kept nothing for it, on the least memory
	// that its runs need.
	e := sizedNode(least, nil)
	e.holdCompanyWork(e.boot, without)
	n := e.budgetNode(e.boot)
	n.Runs = c.Config.HostRuns()
	lines := n.Of(int64(least)<<20, 0)
	e.boxMemory.Store(&boxMemory{memory: int64(least) << 20, engine: lines.Kept() - lines.Boxes})
	if err := e.boxesWanted(t.Context(), c.Config); err != nil {
		t.Errorf("the first revision with email is refused: %v", err)
	}
}

// EMAIL'S LINE IS KEPT FIRST among those that a node may do without: a server too small for it takes no
// email, while a module's programs and Ask Crewlet's box run without theirs. So on a node with room for
// one line it is email's.
//
// Mutation: keep one of the other two first.
func TestEmailsLineIsKeptFirst(t *testing.T) {
	t.Parallel()
	c := emailCompany(t, strings.Replace(emailDoc, "  sandbox:\n", "    asks: {model: haiku}\n  sandbox:\n", 1)+
		"assistant: {model: asks}\n"+moduletest.Installed).Config
	if err := c.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: programmedDesk}); err != nil {
		t.Fatal(err)
	}
	without := *c
	without.Email.Enabled = false
	keeps := func(mib int, c *config.Company) nodebudget.Node {
		e := sizedNode(mib, nil)
		e.holdCompanyWork(e.boot, c)
		return e.budgetNode(e.boot)
	}
	enough := sort.Search(64<<10, func(mib int) bool { return keeps(mib, c).Email > 0 })
	if n := keeps(enough, c); n.Programs || n.Assistant {
		t.Errorf("from %d MiB on it keeps a line for email, and then also for programs %v and for questions %v", enough, n.Programs, n.Assistant)
	}
	if n := keeps(enough, &without); !n.Programs || !n.Assistant {
		t.Errorf("the premise: with %d MiB and no email it keeps a line for programs %v and for questions %v", enough, n.Programs, n.Assistant)
	}
}

// A NODE SAYS ONCE THAT IT KEEPS NO MEMORY FOR EMAIL: as it starts without room for it, or with the first
// revision that gives the agents email, after its lines were sized without, and not with every one since.
//
// Mutations, each red: say it in only one of the two; with each revision; or of a node that keeps it.
func TestANodeSaysOnceThatItKeepsNoMemoryForEmail(t *testing.T) {
	logs, c := captureLogs(t), emailCompany(t, emailDoc)
	small, large, late := sizedNode(2<<10, nil), sizedNode(64<<10, nil), sizedNode(64<<10, nil)
	for _, step := range []struct {
		what string
		does func()
		said int
	}{
		{"one starts without room for it", func() { small.holdCompanyWork(small.boot, c.Config) }, 1},
		{"one starts with it", func() { large.holdCompanyWork(large.boot, c.Config) }, 0},
		{"one starts without email", func() { late.holdCompanyWork(late.boot, &config.Company{}) }, 0},
		{"that one gets email", func() { late.linesUnreserved(t.Context(), c.Config, 64<<30) }, 1},
		{"it gets another revision", func() { late.epoch.current.Store(c); late.linesUnreserved(t.Context(), c.Config, 64<<30) }, 0},
		{"the one with a line gets a revision", func() { large.linesUnreserved(t.Context(), c.Config, 64<<30) }, 0},
	} {
		before := len(logs.records(t))
		step.does()
		said := 0
		for _, line := range logs.records(t)[before:] {
			if line["msg"] == "node_email_memory_unreserved" {
				said++
			}
		}
		if said != step.said {
			t.Errorf("as %s it was said %d times, want %d", step.what, said, step.said)
		}
	}
}

// needed is the figure of a refusal that says how much memory a server needs, in tenths of a GiB.
var needed = regexp.MustCompile(`needs at least (\d+)\.(\d) GiB in all`)

// A SERVER WITHOUT THE MEMORY TAKES NO EMAIL, AND THE FIGURE IT GIVES IS ENOUGH: whoever gives it that
// much has the test say yes, and with a tenth of a GiB less it still says no. It is about the
// settings that run now, so fewer checks at once are enough where more memory isn't there.
//
// Mutations, each red: say yes to any; leave out the engine's own share, or the line for email;
// round the figure down; go by the settings of the start.
func TestAServerWithoutTheMemoryTakesNoEmail(t *testing.T) {
	t.Parallel()
	for name, roles := range map[string][]string{"beside agents": nil, "on its own": {"data", "mail"},
		"beside Gitlet": {"data", "gitlet", "ingress", "mail"}} {
		doc := emailDoc
		if name == "beside Gitlet" {
			doc += "code: {backend: gitlet}\n"
		}
		c := emailCompany(t, doc)
		if e := sizedNode(2<<10, c, roles...); e.hostsGit(c.Config.CodeBackendFor()) != (name == "beside Gitlet") {
			t.Fatalf("%s: the premise, that this server hosts the company's code or not", name)
		}
		short := sizedNode(2<<10, c, roles...).testEmailMemory(t.Context())
		found := needed.FindStringSubmatch(short.Said)
		if short.Answer != coord.MailNo || found == nil || !strings.Contains(short.Said, "It has 2.0 GiB.") || !strings.Contains(short.Said, "up to 8 at once") {
			t.Fatalf("%s, 2 GiB: %+v, want a no with what it needs", name, short)
		}
		whole, _ := strconv.Atoi(found[1] + found[2]) //nolint:errcheck // digits, as the expression has it
		enough := (whole<<10 + 9) / 10
		if got := sizedNode(enough, c, roles...).testEmailMemory(t.Context()); got.Answer != coord.MailYes {
			t.Errorf("%s, the %d MiB it asks for: %+v", name, enough, got)
		}
		if got := sizedNode(enough-103, c, roles...).testEmailMemory(t.Context()); got.Answer != coord.MailNo {
			t.Errorf("%s, a tenth of a GiB less than it asks for: %+v", name, got)
		}
		if len(short.Said) > coord.MaxMailSaidBytes {
			t.Errorf("%s: %d bytes don't fit into the node's record", name, len(short.Said))
		}
		// The models check one email at a time each, which this server has room for.
		one := emailCompany(t, strings.NewReplacer("{model: sonnet}", "{model: sonnet, max_concurrent: 1}",
			"{harness: opencode, model: maker/large}", "{harness: opencode, model: maker/large, max_concurrent: 1}").Replace(doc))
		few := sizedNode(enough-103, c, roles...)
		few.epoch.current.Store(one)
		if got := few.testEmailMemory(t.Context()); got.Answer != coord.MailYes || !strings.Contains(got.Said, "from its next start on") {
			t.Errorf("%s, with fewer checks at once: %+v, want a yes from now on", name, got)
		}
		few.holdCompanyWork(few.boot, one.Config)
		if got := few.testEmailMemory(t.Context()); got.Answer != coord.MailYes || strings.Contains(got.Said, "next start") {
			t.Errorf("%s, once it has started with them: %+v", name, got)
		}
	}
	blind := sizedNode(64<<10, emailCompany(t, emailDoc))
	blind.gitMemory = func() (nodememory.Memory, error) {
		return nodememory.Memory{}, errors.New("reading /proc/meminfo: gone")
	}
	if got := blind.testEmailMemory(t.Context()); got.Answer != coord.MailCantTell {
		t.Errorf("where nobody can read it: %+v", got)
	}
}

// WHAT EMAIL MAY TAKE IS NOT FREE FOR AN AGENT'S RUN while the server works on any, behind a shut door too,
// whether or not it had email when it started, and what it may take past the line of its start isn't either.
//
// Mutations, each red: count nothing of it; count it behind an open door alone, or on a server that does no
// work, or beside a line that holds it.
func TestWhatEmailMayTakeIsNotFreeForRuns(t *testing.T) {
	t.Parallel()
	c := emailCompany(t, emailDoc)
	line := nodebudget.EmailLine(c.Config)
	for _, tc := range []struct {
		name  string
		works bool
		kept  int64
		want  int64
	}{
		{"started without email", true, 0, line},
		{"started with fewer checks at once", true, line - 1<<20, 1 << 20},
		{"started with more", true, line + 1<<20, 0},
		{"started with it", true, line, 0},
		{"works on none", false, 0, 0},
	} {
		e := sizedNode(16<<10, c)
		e.email.server.state, e.email.server.works = coord.MailShut, tc.works
		if got := e.unreserved(&boxMemory{email: tc.kept, room: sandbox.BoxRoom{Memory: 1}}); got != tc.want {
			t.Errorf("%s: %d of the node's memory are not free, want %d", tc.name, got, tc.want)
		}
	}
	if got := (&Engine{}).unreserved(&boxMemory{}); got != 0 {
		t.Errorf("a node without a company: %d", got)
	}
}

// A MAIL SERVER IS A NODE WITH THE ROLE: no other keeps memory for email or asks a test of a mail
// server, also where it holds the company's records.
//
// Mutation: go by the records alone.
func TestOnlyANodeWithTheRoleIsAMailServer(t *testing.T) {
	t.Parallel()
	c := emailCompany(t, emailDoc)
	for _, tc := range []struct {
		roles []string
		is    bool
	}{
		{nil, true}, {[]string{"data", "mail"}, true}, {[]string{"data", "ingress", "seats", "workers"}, false}, {[]string{"seats"}, false},
	} {
		e := sizedNode(1<<10, c, tc.roles...)
		if e.mailServer() != tc.is || (e.emailLine(c.Config) > 0) != tc.is {
			t.Errorf("a node of %v is a mail server %v, and keeps %d, want %v", tc.roles, e.mailServer(), e.emailLine(c.Config), tc.is)
		}
		due := slices.ContainsFunc(e.emailTests(), func(test emailTest) bool { return test.where != emailWhereNode && e.emailTestDue(test) })
		if due != tc.is {
			t.Errorf("a node of %v asks a test of a mail server %v, want %v", tc.roles, due, tc.is)
		}
	}
	if fmt.Sprint(placement.Vocabulary()) != "[data gitlet ingress mail seats workers]" {
		t.Error("the premise: these are the roles there are")
	}
}
