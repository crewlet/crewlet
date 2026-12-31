package capability_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/capability"
	"github.com/crewlet/crewlet/internal/config"
	_ "github.com/crewlet/crewlet/internal/module/connection" // answers for a company's connections
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/toolname"
)

// atDesk is what an agent reaches at a company with two connections to one
// module, on at the first where the document says so.
func atDesk(t *testing.T, definition, on string) capability.Snapshot {
	t.Helper()
	c, err := config.ParseCompanyDocument([]byte("name: Acme\n" + moduletest.Installed +
		"integrations: {desk: {}, desk_eu: {module: desk}}\n" +
		"roles: [{name: SRE, handle: sre, integrations: {desk: {enabled: " + on + "}}}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: definition}); err != nil {
		t.Fatal(err)
	}
	return capability.Take(capability.Input{Company: c, Handle: "sre", Observed: map[seataccess.Lane]seataccess.Observed{
		"desk": {Exists: true, Enabled: true}}})
}

// sharedDesk is the desk with nothing for each agent, which so acts there as the
// company does.
func sharedDesk() string {
	from, to := strings.Index(moduletest.Desk, "\nagent:\n"), strings.Index(moduletest.Desk, "\nauth:\n")
	return strings.Replace(moduletest.Desk[:from]+moduletest.Desk[to:],
		"  agent: {headers: {Authorization: \"Bearer {agent.token}\"}}\n", "", 1)
}

// AN AGENT READS WHAT IT HAS AT A CONNECTED MODULE beside the engine's own
// integrations, by the app's name, and whose account it acts through there: its
// own, or the company's where the module has nothing for each agent.
func TestAnAgentReadsWhatItHasAtAModule(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ definition, reads, told string }{
		"its own account": {moduletest.Desk, "- Acme Desk: your own account. ", "Acme Desk: you now have your own account."},
		"the company's":   {sharedDesk(), "- Acme Desk: the company's account. ", "Acme Desk: you now have access through the company's account."},
	} {
		off, on := atDesk(t, tc.definition, "false"), atDesk(t, tc.definition, "true")
		text := capability.YourAccess(on, nil)
		for _, want := range []string{
			tc.reads + "Your Crewlet grant sets this; an administrator changes it under Company › Integrations › Acme Desk › Agents.",
			"- Not in your Crewlet grant: Acme Desk (desk_eu). ",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("%s: Your access lacks %q:\n%s", name, want, text)
			}
		}
		if got := off.NotGranted; !slices.Equal(got, []string{"desk", "desk_eu"}) {
			t.Errorf("%s: off, it is not granted %q", name, got)
		}
		var lines []string
		for _, c := range capability.Diff(off, on) {
			lines = append(lines, c.Line)
		}
		if !slices.Equal(lines, []string{tc.told}) {
			t.Errorf("%s: turning it on is told as %q, want %q", name, lines, tc.told)
		}
	}
}

// AN AGENT READS WHAT IT LACKS AT A MODULE, and how to ask for it: the permissions the
// module gives one by one that its grant leaves out, by the names a person reads, and
// the words request_access takes for them.
//
// Mutation: read the permissions of this build's own integrations alone, and the agent
// is told neither.
func TestAnAgentReadsWhatItLacksAtAModule(t *testing.T) {
	t.Parallel()
	c := &config.Company{Name: "Acme",
		Modules:      map[string]config.Module{"hub": {Source: "ghcr.io/acme/crewlet-hub", Version: "1.0.0", Digest: moduletest.Digest}},
		Integrations: config.Integrations{Connections: map[string]config.Connection{"hub": {}}},
		Roles: []config.Role{{Name: "SRE", Handle: "sre", Integrations: config.RoleIntegrations{
			Connections: map[string]config.RoleConnection{"hub": {Enabled: on(), Scope: []string{"acme/web"},
				Permissions: map[string]config.PermissionLevel{"contents": config.PermissionRead}}}}}}}
	if err := c.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: moduletest.Hub}); err != nil {
		t.Fatal(err)
	}
	text := capability.YourAccess(capability.Take(capability.Input{Company: c, Handle: "sre",
		Observed: map[seataccess.Lane]seataccess.Observed{"hub": {Exists: true, Enabled: true,
			Ceiling: seataccess.Permissions{"contents": config.PermissionRead}}}}), []string{toolname.RequestAccess})
	for _, want := range []string{
		"- Acme Hub (acme/web): Contents Read-only. Not in your Crewlet grant: Issues, Workflows. ",
		"Acme Hub › Agents. Ask for one with request_access: `integration` is `hub`, `permission` its name here, " +
			"and `level` `read` or `write`.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("Your access lacks %q:\n%s", want, text)
		}
	}
}

// AN UPDATE OF A MODULE IS NO CHANGE to what an agent may do, whether it brings a
// new title or has the agent act as the company: its next turn reads both.
func TestAModulesUpdateIsNoChangeOfAccess(t *testing.T) {
	t.Parallel()
	was := atDesk(t, moduletest.Desk, "true")
	for definition, reads := range map[string]string{
		strings.Replace(moduletest.Desk, "title: Acme Desk\n", "title: Acme Support\n", 1): "- Acme Support: your own account.",
		sharedDesk(): "- Acme Desk: the company's account.",
	} {
		is := atDesk(t, definition, "true")
		if text := capability.YourAccess(is, nil); !strings.Contains(text, reads) {
			t.Fatalf("the update is not read, want %q:\n%s", reads, text)
		}
		if was.Digest() != is.Digest() || len(capability.Diff(was, is)) != 0 {
			t.Errorf("%q is told as the change %+v", reads, capability.Diff(was, is))
		}
	}
}

// WHAT AN AGENT IS NOT ON AT IS NAMED ONLY SO FAR: a company may have a hundred
// connections, and every one named stands in every prompt.
func TestTheIntegrationsNotGrantedAreBounded(t *testing.T) {
	t.Parallel()
	s := capability.Snapshot{V: capability.Version, Names: map[string]string{}}
	for i := range config.MaxConnections {
		lane := fmt.Sprintf("desk_%03d", i)
		s.NotGranted = append(s.NotGranted, lane)
		s.Names[lane] = "Acme Desk (" + lane + ")"
	}
	text := capability.YourAccess(s, nil)
	if n := strings.Count(text, "Acme Desk"); n != capability.MaxNotGranted {
		t.Errorf("%d are named, want %d", n, capability.MaxNotGranted)
	}
	if want := fmt.Sprintf(", and %d more. An administrator", config.MaxConnections-capability.MaxNotGranted); !strings.Contains(text, want) {
		t.Errorf("Your access lacks %q:\n%s", want, text)
	}
	if own := len(seataccess.Lanes()); own > capability.MaxNotGranted {
		t.Errorf("the engine's own %d integrations are not all named", own)
	}
}

// AN AGENT THAT WORKS AS THE COMPANY READS THAT IT DOES, and that it has its access: its own
// account there, turned off, is no access it waits for.
func TestAnAgentReadsWhoseAccountItWorksWith(t *testing.T) {
	t.Parallel()
	for _, identity := range []string{"own", "company"} {
		c, err := config.ParseCompanyDocument([]byte("name: Acme\n" + moduletest.Installed +
			"integrations: {desk: {}}\nroles: [{name: SRE, handle: sre, integrations: {desk: {enabled: true, identity: " + identity + "}}}]\n"))
		if err != nil {
			t.Fatal(err)
		}
		if err := c.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: moduletest.Shared("allowed")}); err != nil {
			t.Fatal(err)
		}
		in := capability.Take(capability.Input{Company: c, Handle: "sre", Observed: map[seataccess.Lane]seataccess.Observed{
			"desk": {Exists: true}}}).Integrations[0]
		if in.On != (identity == "company") || in.Shared != (identity == "company") {
			t.Errorf("as %s it reads %+v", identity, in)
		}
	}
}
