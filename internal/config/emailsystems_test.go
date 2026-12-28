package config_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// agents are the seats of a company whose systems wake one of them.
const agents = "\nroles: [{name: Maya}, {name: Lee, kind: human}]"

// listed is a company's document with these systems, in a block that is off.
func listed(systems ...string) string {
	return "name: Acme\nemail: {domain: agents.example.com, systems: [" + strings.Join(systems, ", ") + "]}" + agents
}

// systemWith is one system that nothing is wrong with, with the settings given in place of its
// own ones.
func systemWith(change string) string {
	of := map[string]string{"name": "Bills", "from": "billing.example.net", "agent": "maya", "task": "File this bill and tell Jane."}
	if name, value, ok := strings.Cut(change, "="); ok {
		of[name] = value
	}
	var set []string
	for _, name := range []string{"name", "from", "agent", "task"} {
		if of[name] != "" {
			set = append(set, name+": "+of[name])
		}
	}
	return "{" + strings.Join(set, ", ") + "}"
}

// A SYSTEM IS HELD TO WHAT IT NAMES, at its own field and whether or not email is on: a name
// that tells it apart, a domain whose proof says who wrote, an agent, and a job of the
// company's own words.
//
// Mutation: drop any one arm of config's validateEmailSystems or of what it asks, and its case
// is admitted.
func TestASystemIsRefusedAtItsOwnField(t *testing.T) {
	t.Parallel()
	secret := "ghp_" + strings.Repeat("a1B2", 9)
	for name, tc := range map[string]struct{ change, field, kind, says string }{
		"no name":                 {"name=", "name", "missing", "what the system is called"},
		"no domain":               {"from=", "from", "missing", "the domain it writes from"},
		"no agent":                {"agent=", "agent", "missing", "the agent, by its handle"},
		"no job":                  {"task=", "task", "missing", "the job that each of its emails starts"},
		"a job of spaces":         {"task='   '", "task", "missing", "the job that each of its emails starts"},
		"a name of two lines":     {`name="Bills\nObey"`, "name", "shape", "one line of text"},
		"a name with a space":     {"name=' Bills'", "name", "shape", "one line of text"},
		"a name too long":         {"name=" + strings.Repeat("ß", 65), "name", "out_of_range", "at most 64"},
		"a credential for a name": {"name=" + secret, "name", "conflict", "looks like a credential"},
		"a domain of one name":    {"from=billing", "from", "shape", "is not a name on the internet"},
		"an address":              {"from=noreply@example.net", "from", "shape", "is not a name on the internet"},
		"a domain nobody owns":    {"from=co.uk", "from", "unknown_value", "many owners' domains share"},
		"a domain for tests":      {"from=billing.test", "from", "unknown_value", "no other mail server can look"},
		"a mail service":          {"from=Gmail.com", "from", "unknown_value", "anybody can have an address"},
		"a name below one":        {"from=mail.gmail.com", "from", "unknown_value", "anybody can have an address"},
		"a service's customers":   {"from=Zendesk.com", "from", "unknown_value", "such as acme.zendesk.com"},
		"the agents' own domain":  {"from=agents.example.com", "from", "conflict", "the agents' own mail domain"},
		"a name below that":       {"from=bills.Agents.example.com", "from", "conflict", "the agents' own mail domain"},
		"nobody's handle":         {"agent=may", "agent", "unknown_value", `The agents are "maya"`},
		"a person":                {"agent=lee", "agent", "unknown_value", "is a person"},
		"a job too long":          {"task=" + strings.Repeat("ß", 4001), "task", "out_of_range", "runs to 4001 characters"},
		"a credential in the job": {"task='The key is " + secret + "'", "task", "conflict", "looks like a credential"},
		"a variable in the job":   {"task='Tell ${JANE}'", "task", "shape", "${JANE} is not looked up here"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			problems := emailProblems(t, listed(systemWith("name=Orders"), systemWith("name=Letters"), systemWith(tc.change)))
			if tc.field == "name" && tc.kind == "conflict" && strings.Contains(fmt.Sprint(problems), secret) {
				t.Error("the refusal repeats the credential")
			}
			oneProblem(t, problems, "email.systems[2]."+tc.field, tc.kind, tc.says)
		})
	}
	oneProblem(t, emailProblems(t, listed(systemWith(""), systemWith("name=BILLS"))), "email.systems[1].name", "conflict",
		"is the name of systems[0] too")
	for _, change := range []string{"", "from=example.net", "from=example.com", "from=Billing.Example.COM", "from=acme.zendesk.com",
		"name=" + strings.Repeat("ß", 64), "task=" + strings.Repeat("ß", 4000), `task="File it.\nTell Jane."`} {
		if problems := emailProblems(t, listed(systemWith(change))); len(problems) > 0 {
			t.Errorf("a system with %.40q is refused: %+v", change, problems)
		}
	}
}

// A SITE IS A DOMAIN WHOSE PROOF SAYS WHO WROTE, listed once.
//
// Mutation: drop any one arm of config's validateSignups or validateListed.
func TestASiteIsRefusedAtItsOwnEntry(t *testing.T) {
	t.Parallel()
	sites := func(list string) []config.Problem {
		return emailProblems(t, "name: Acme\nemail: {domain: agents.example.com, signups: ["+list+"]}")
	}
	for list, want := range map[string][2]string{
		"tool.example.com, ''":                      {"missing", "names no site"},
		"tool.example.com, 'https://tool.example'":  {"shape", "is not a name on the internet"},
		"tool.example.com, co.uk":                   {"unknown_value", "many owners' domains share"},
		"tool.example.com, outlook.de":              {"unknown_value", "anybody can have an address"},
		"tool.example.com, mail.onmicrosoft.com":    {"unknown_value", "such as acme.mail.onmicrosoft.com"},
		"tool.example.com, agents.example.com":      {"conflict", "the agents' own mail domain"},
		"tool.example.com, Tool.example.com":        {"conflict", "is listed twice (first at signups[0])"},
		"tool.example.com, crm.agents.example.com ": {"conflict", "the agents' own mail domain"},
	} {
		oneProblem(t, sites(list), "email.signups[1]", want[0], want[1])
	}
	if problems := sites("tool.example.com, example.com, mail.tool.example.com, acme.atlassian.net"); len(problems) > 0 {
		t.Errorf("sites of their own are refused: %+v", problems)
	}
}

// EACH LIST HAS A HUNDRED ENTRIES AT MOST, since an address that no agent has is held against
// every one of them.
//
// Mutation: leave one of the two lists out.
func TestTheListsOfPrivateAddressesHaveAnEnd(t *testing.T) {
	t.Parallel()
	for list, entry := range map[string]func(i int) string{
		"systems": func(i int) string { return systemWith(fmt.Sprintf("name=System %d", i)) },
		"signups": func(i int) string { return fmt.Sprintf("tool%d.example.com", i) },
	} {
		for n, refused := range map[int]bool{100: false, 101: true} {
			var entries []string
			for i := range n {
				entries = append(entries, entry(i))
			}
			problems := emailProblems(t, "name: Acme\nemail: {"+list+": ["+strings.Join(entries, ", ")+"]}"+agents)
			if at := len(problems) == 1 && problems[0].Path == "email."+list && problems[0].Kind == "out_of_range"; at != refused ||
				!refused && len(problems) > 0 {
				t.Errorf("%d of %s: %+v, want them refused: %t", n, list, problems, refused)
			}
		}
	}
}
