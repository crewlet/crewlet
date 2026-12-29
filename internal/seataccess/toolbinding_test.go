package seataccess_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// A PER-SEAT SERVER THAT READS NO AGENT'S CREDENTIAL IS REPORTED by its
// integration's sync: it would start, and act as nobody.
func TestASyncReportsAToolDeclaredWithNoCredentialBinding(t *testing.T) {
	t.Parallel()
	h := newHarness()
	c := company(&config.RoleConnection{Enabled: yes(), Level: "a"})
	c.MCPServers = []config.MCPServer{
		{Name: "robots", Transport: config.TransportStdio, Command: "my-robots-server", Shared: org.Off()},
	}
	report := h.sync(t, c, nil)
	var found *integration.Finding
	for i := range report.Findings {
		if report.Findings[i].Subject == "mcp_servers.robots" {
			found = &report.Findings[i]
		}
	}
	if found == nil || found.Kind != integration.FindingCredentialMissing || found.Remedy == "" {
		t.Fatalf("findings = %+v, want the unbound server named", report.Findings)
	}

	// RECOGNISED, OR DECLARED, it is bound and not reported.
	c.MCPServers[0].SeatCredentials = []config.SeatCredential{{Kind: "robots", Key: "ROBOTS_KEY"}}
	for _, f := range newHarness().sync(t, c, nil).Findings {
		if f.Subject == "mcp_servers.robots" {
			t.Errorf("a declared server was reported: %+v", f)
		}
	}
}

// THE TOOL STATE COMES FROM THE RESOLVED BINDING, not from a server's name:
// a recognised server under any name is the seat's tool, a server reading
// another integration's credential is not, and Jira and Confluence are the
// engine's own tools until a server reads the Atlassian credential.
func TestTheToolStateComesFromTheResolvedBinding(t *testing.T) {
	t.Parallel()
	server := func(name, command string) config.MCPServer {
		return config.MCPServer{Name: name, Transport: config.TransportStdio, Command: command, Shared: org.Off()}
	}
	off := func(s config.MCPServer) config.MCPServer {
		s.Enabled = org.Off()
		return s
	}
	live := held("a")
	cases := []struct {
		name string
		c    *config.Company
		lane seataccess.Lane
		want seataccess.ToolState
	}{
		{"a server reading another integration", &config.Company{MCPServers: []config.MCPServer{
			server("jira", "scw")}}, seataccess.LaneJira, seataccess.ToolBuiltin},
		{"Jira on the engine's own tools", &config.Company{}, seataccess.LaneJira, seataccess.ToolBuiltin},
		{"Jira through mcp-atlassian", &config.Company{MCPServers: []config.MCPServer{
			server("atl", "mcp-atlassian")}}, seataccess.LaneJira, seataccess.ToolLive},
		// The engine's own tools read the Atlassian credential whether or
		// not a server does, so a server turned off leaves Jira builtin.
		{"Jira with mcp-atlassian turned off", &config.Company{MCPServers: []config.MCPServer{
			off(server("atl", "mcp-atlassian"))}}, seataccess.LaneJira, seataccess.ToolBuiltin},
		// One server on is the lane's tool, whatever else is off.
		{"one of two servers turned off", &config.Company{MCPServers: []config.MCPServer{
			off(server("atl", "mcp-atlassian")), server("atl-2", "mcp-atlassian")}},
			seataccess.LaneJira, seataccess.ToolLive},
	}
	for _, tc := range cases {
		if got := seataccess.ToolStateOf(tc.c, tc.lane, on("a"), live); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A LANE IS UNMOVED by a box naming its credential: what a person hands a box
// is no tool of the lane's.
func TestABoxNamingACredentialIsNoTool(t *testing.T) {
	t.Parallel()
	boxed := &config.Company{Roles: []config.Role{{Name: "QA", Handle: "qa",
		Sandbox: &config.RoleSandbox{Env: map[string]string{"JIRA_TOKEN": "${ATLASSIAN_TOKEN_QA}"}}}}}
	if got := seataccess.ToolStateOf(boxed, seataccess.LaneJira, on("a"), held("a")); got != seataccess.ToolBuiltin {
		t.Errorf("Jira with its token in the box = %q, want builtin", got)
	}
}

// EVERY LANE A SERVER READS NAMES THAT SERVER'S ENTRY: the company's own where
// it declares one (an enabled one first), else the catalogue's conventional
// name; SSH, which the engine's own tools reach, names none.
func TestEveryLaneAServerReadsNamesItsEntry(t *testing.T) {
	t.Parallel()
	for lane, want := range map[seataccess.Lane]string{
		robots:              "",
		seataccess.LaneJira: "atlassian", seataccess.LaneConfluence: "atlassian",
		seataccess.LaneSSH: "",
	} {
		if got := seataccess.ToolServerOf(&config.Company{}, lane); got != want {
			t.Errorf("%s: %q, want %q", lane, got, want)
		}
	}
	bound := []config.SeatCredential{{Kind: "robots", Key: "ROBOTS_KEY"}}
	declared := &config.Company{MCPServers: []config.MCPServer{
		{Name: "robots-off", Transport: config.TransportStdio, Command: "my-robots-server", Shared: org.Off(),
			Enabled: org.Off(), SeatCredentials: bound},
		{Name: "robots-ours", Transport: config.TransportStdio, Command: "my-robots-server", Shared: org.Off(),
			SeatCredentials: bound},
	}}
	if got := seataccess.ToolServerOf(declared, robots); got != "robots-ours" {
		t.Errorf("a declared server: %q, want the enabled one, robots-ours", got)
	}
	declared.MCPServers = declared.MCPServers[:1]
	if got := seataccess.ToolServerOf(declared, robots); got != "robots-off" {
		t.Errorf("only a declared server turned off: %q, want robots-off", got)
	}
}
