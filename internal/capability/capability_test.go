package capability_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/capability"
	"github.com/crewlet/crewlet/internal/config"
	_ "github.com/crewlet/crewlet/internal/module/connection" // answers for a company's connections
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/seataccess"
)

func on() *bool { v := true; return &v }

// robotsDigest is the package the robots are installed from.
const robotsDigest = "sha256:2222222222222222222222222222222222222222222222222222222222222222"

// robotsWords are the robots' levels, as their catalog hands them.
var robotsWords = capability.Words{Levels: []seataccess.Level{
	{ID: "view", Name: "View", Note: "Reads projects."},
	{ID: "build", Name: "Build", Note: "Everything View does, plus starting a build."},
	{ID: "admin", Name: "Admin", Note: "Everything Build does, plus managing members."},
}}

// hubOffers is a code hub whose module gives each agent an app, with the four
// permissions these cases move.
var hubOffers = func() string {
	from, to := strings.Index(moduletest.Hub, "      issues: "), strings.Index(moduletest.Hub, "    always: ")
	return moduletest.Hub[:from] + "      checks: {label: Checks}\n      statuses: {label: Commit statuses}\n" +
		"      workflows: {label: Workflows, only: write}\n" + moduletest.Hub[to:]
}()

// company is one with a code hub, robots and SSH connected and an
// SRE seat on at the first two.
func company() *config.Company {
	c := &config.Company{
		Name:     "Example",
		Mission:  "Ship it.",
		Policies: []string{"Only the SRE operates production.", "Every change is reviewed."},
		Modules: map[string]config.Module{"hub": {Source: "ghcr.io/acme/crewlet-hub", Version: "1.0.0", Digest: moduletest.Digest},
			"robots": {Source: "ghcr.io/acme/crewlet-robots", Version: "1.0.0", Digest: robotsDigest}},
		Integrations: config.Integrations{
			SSH:         &config.SSH{},
			Connections: map[string]config.Connection{"hub": {}, "robots": {}},
		},
		Roles: []config.Role{{
			Name: "Site Reliability Engineer", Handle: "sre", Kind: org.KindAgent,
			Integrations: config.RoleIntegrations{
				Connections: map[string]config.RoleConnection{"hub": {Enabled: on(), Scope: []string{"acme/web", "acme/api"},
					Permissions: map[string]config.PermissionLevel{
						"contents": config.PermissionWrite, "checks": config.PermissionRead, "statuses": config.PermissionRead,
					}},
					"robots": {Enabled: on(), Level: "build"}},
			},
		}},
	}
	if err := c.AttachModules(context.Background(), moduletest.Packages{moduletest.Digest: hubOffers, robotsDigest: moduletest.Robots}); err != nil {
		panic(err)
	}
	return c
}

// atLevel puts the SRE of c at level on the robots.
func atLevel(c *config.Company, level string) {
	part := c.Roles[0].Integrations.Connections["robots"]
	part.Level = level
	c.Roles[0].Integrations.Connections["robots"] = part
}

// narrowed has the SRE of c work in repos alone at the hub.
func narrowed(c *config.Company, repos ...string) {
	part := c.Roles[0].Integrations.Connections["hub"]
	part.Scope = repos
	c.Roles[0].Integrations.Connections["hub"] = part
}

// input is the SRE's input: both accounts made, the hub's app not yet allowed
// commit statuses.
func input(c *config.Company) capability.Input {
	return capability.Input{
		Company: c, Handle: "sre",
		Observed: map[seataccess.Lane]seataccess.Observed{
			"hub": {Exists: true, Enabled: true,
				Ceiling: seataccess.Permissions{"contents": config.PermissionWrite, "checks": config.PermissionRead}},
			"robots": {Exists: true, Enabled: true,
				Credential: &seataccess.Credential{Variable: "ROBOTS_SEAT_SRE", MintedAt: time.Unix(1, 0)}},
		},
		Words: map[seataccess.Lane]capability.Words{
			"robots": robotsWords,
		},
		Tools: []capability.ToolServer{{Server: "sentry", Allow: []string{"list_issues"},
			Approve: []string{"resolve_issue"}}},
	}
}

// A LEVEL ITS VENDOR DOES NOT LIST NOW IS READ BY THE NAME IT HAD LAST: an offer has it apart
// from the levels it lists, and an agent's snapshot is worded from both.
//
// Mutation: word an offer by what it lists alone, and the id is all there is to read.
func TestALevelNoLongerListedKeepsItsName(t *testing.T) {
	t.Parallel()
	in := input(company())
	atLevel(in.Company, "r7")
	in.Words["robots"] = capability.OfferedWords(in.Company, "robots", seataccess.Options{Lane: "robots",
		UnlistedLevels: []seataccess.Level{{ID: "r7", Name: "Release manager", Note: "It ships."}}})
	robots := capability.Take(in).Integrations[1]
	if robots.Level != "r7" || robots.LevelName != "Release manager" || robots.LevelNote != "It ships." {
		t.Errorf("the level reads %q, %q, %q", robots.Level, robots.LevelName, robots.LevelNote)
	}
}

func TestASnapshotReadsWhatTheSeatReaches(t *testing.T) {
	t.Parallel()
	s := capability.Take(input(company()))
	if len(s.Integrations) != 2 || s.Integrations[0].Lane != "hub" || s.Integrations[1].Lane != "robots" {
		t.Fatalf("integrations = %+v, want the hub then the robots", s.Integrations)
	}
	hub, robots := s.Integrations[0], s.Integrations[1]
	if !robots.On || robots.Level != "build" || robots.LevelName != "Build" || robots.LevelNote == "" {
		t.Errorf("robots = %+v", robots)
	}
	if hub.Pending != "statuses:read" || hub.Permissions["statuses"] != "" || hub.Permissions["contents"] != "write" {
		t.Errorf("hub = %+v, want statuses pending and not in effect", hub)
	}
	if !slices.Equal(hub.Scope, []string{"acme/api", "acme/web"}) {
		t.Errorf("hub scope = %v, want sorted", hub.Scope)
	}
	if !slices.Equal(s.NotGranted, []string{"ssh"}) {
		t.Errorf("not granted = %v", s.NotGranted)
	}
	text := capability.YourAccess(s, nil)
	for _, want := range []string{
		"## Your access",
		"Crewlet holds each to the grant an administrator sets for you, whatever a vendor's own settings say",
		"- Acme Robots: Build. Everything View does, plus starting a build. Your Crewlet grant " +
			"sets this; an administrator changes it under Company › Integrations › Acme Robots › Agents.",
		"- Acme Hub (acme/api, acme/web): Checks Read-only, Contents Read and write.",
		"Requested in your Crewlet grant and not in effect yet, until an owner " +
			"accepts the app's new permissions at Acme Hub: Commit statuses Read-only.",
		"Not in your Crewlet grant: Workflows. Your Crewlet grant sets this; an administrator " +
			"changes it under Company › Integrations › Acme Hub › Agents.",
		"- Not in your Crewlet grant: SSH. An administrator grants an integration under " +
			"Company › Integrations, then the integration's Agents tab.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("Your access lacks %q:\n%s", want, text)
		}
	}
}

// A PERMISSION THE APP HOLDS AND THE GRANT LEAVES OUT is said to be the grant's
// alone, at the level the app holds it, so an agent asks for it in Crewlet and
// knows what past that level still waits on an owner; and since
// the app's registration is not the seat's access, its moving is never a
// change and leaves the digest as it was.
func TestAPermissionOnlyTheAppHoldsIsTheGrantsToAdd(t *testing.T) {
	t.Parallel()
	c := company()
	delete(c.Roles[0].Integrations.Connections["hub"].Permissions, "checks")
	in := input(c)
	hub := in.Observed["hub"]
	hub.Ceiling = seataccess.Permissions{"contents": config.PermissionWrite, "checks": config.PermissionRead,
		"statuses": config.PermissionRead, "workflows": config.PermissionWrite}
	in.Observed["hub"] = hub
	held := capability.Take(in)
	if got := held.Integrations[0].AppHolds; !maps.Equal(got, map[string]string{"checks": "read", "workflows": "write"}) {
		t.Fatalf("app holds = %v, want checks read-only and workflows", got)
	}
	if text := capability.YourAccess(held, nil); !strings.Contains(text,
		"Not in your Crewlet grant: Checks (the app already holds it at Read-only, so that waits on "+
			"nothing at Acme Hub; Read and write waits on an owner accepting it there), "+
			"Workflows (the app already holds it at Read and write, so nothing at Acme Hub waits).") {
		t.Errorf("Your access does not say what the app holds, at its level:\n%s", text)
	}
	hub.Ceiling = seataccess.Permissions{"contents": config.PermissionWrite, "statuses": config.PermissionRead}
	in.Observed["hub"] = hub
	notHeld := capability.Take(in)
	if string(held.JSON()) == string(notHeld.JSON()) {
		t.Fatal("the app's registration moved and the snapshot did not say so")
	}
	if held.Digest() != notHeld.Digest() {
		t.Error("the app's registration alone moved the digest, which unsettles a pending review")
	}
	if changes := capability.Diff(held, notHeld); len(changes) != 0 {
		t.Errorf("the app's registration alone moved, and a change was told: %+v", changes)
	}
	if changes := capability.Diff(notHeld, held); len(changes) != 0 {
		t.Errorf("the app's registration alone moved back, and a change was told: %+v", changes)
	}
}

// A BASELINE TOLD BEFORE THE APP'S REGISTRATION WAS PART OF A SNAPSHOT (version
// 2) is no change from one that holds it, where nothing else moved.
func TestAnOlderBaselineIsNoChangeFromWhatTheAppHolds(t *testing.T) {
	t.Parallel()
	in := input(company())
	hub := in.Observed["hub"]
	hub.Ceiling = seataccess.Permissions{"contents": config.PermissionWrite, "checks": config.PermissionRead,
		"workflows": config.PermissionWrite}
	in.Observed["hub"] = hub
	now := capability.Take(in)
	if now.V != capability.Version || now.V < 3 {
		t.Fatalf("snapshot version = %d, want this build's (at least 3)", now.V)
	}
	old := now
	old.V = 2
	old.Integrations = slices.Clone(now.Integrations)
	for i := range old.Integrations {
		old.Integrations[i].AppHolds = nil
	}
	parsed, err := capability.Parse(old.JSON())
	if err != nil {
		t.Fatal(err)
	}
	if changes := capability.Diff(parsed, now); len(changes) != 0 {
		t.Errorf("a version 2 baseline against the same access told %+v", changes)
	}
}

// THE SECTION IS ABSENT FOR A COMPANY THAT CONNECTS NO INTEGRATION.
func TestYourAccessIsAbsentWithNoIntegration(t *testing.T) {
	t.Parallel()
	c := company()
	c.Integrations = config.Integrations{}
	if got := capability.YourAccess(capability.Take(input(c)), nil); got != "" {
		t.Errorf("Your access = %q, want none", got)
	}
}

// THE SYSTEM PROMPT CARRIES THE SECTION ON EVERY TURN, right after the
// policies, as YourAccess renders it.
func TestYourAccessIsInEverySystemPrompt(t *testing.T) {
	t.Parallel()
	access := capability.YourAccess(capability.Take(input(company())), nil)
	seat := prompts.Seat{Role: &org.Role{Name: "Site Reliability Engineer"},
		Org: &org.Organization{Name: "Example", Policies: []string{"Only the SRE operates production."}}}
	for _, in := range []prompts.ExecutorInput{
		{Access: access},
		{Access: access, OpenAsks: "- an ask", ThreadContext: "- a message"},
	} {
		p := prompts.BuildExecutor(seat, in)
		if !strings.Contains(p.Text, "\n"+access) {
			t.Fatalf("the system prompt lacks Your access:\n%s", p.Text)
		}
		keys := keysOf(p)
		i := slices.Index(keys, prompts.KeyAccess)
		if i < 1 || keys[i-1] != "policies" {
			t.Errorf("outline = %v, want %q right after the policies", keys, prompts.KeyAccess)
		}
	}
	if p := prompts.BuildExecutor(seat, prompts.ExecutorInput{}); slices.Contains(keysOf(p), prompts.KeyAccess) {
		t.Errorf("a prompt with no access rendered the section: %v", keysOf(p))
	}
}

// keysOf is a prompt's outline, by key.
func keysOf(p prompts.Prompt) []string {
	out := make([]string, 0, len(p.Sections))
	for _, s := range p.Sections {
		out = append(out, s.Key)
	}
	return out
}

// NOTHING BUT ACCESS MOVES THE DIGEST: a rotation, the mission, a profile,
// timestamps and the order lists were written in leave the section's bytes
// as they were, and a level moves both.
func TestYourAccessIsByteStableWhileAccessIs(t *testing.T) {
	t.Parallel()
	base := capability.Take(input(company()))
	same := []func(*config.Company, *capability.Input){
		func(c *config.Company, _ *capability.Input) { c.Mission, c.Vision = "Ship more.", "Everywhere." },
		func(c *config.Company, _ *capability.Input) {
			c.Roles[0].Goal, c.Roles[0].Backstory = "Keep it up.", "Ran a pager."
		},
		func(c *config.Company, _ *capability.Input) {
			c.Policies = []string{c.Policies[1], c.Policies[0]}
			narrowed(c, "acme/api", "acme/web", "acme/api")
		},
		func(_ *config.Company, in *capability.Input) {
			robots := in.Observed["robots"]
			robots.Credential = &seataccess.Credential{Variable: "ROBOTS_SEAT_SRE", MintedAt: time.Unix(9_999, 0)}
			robots.CreatedAt, robots.ChangedByHandAt = time.Unix(5, 0), time.Unix(6, 0)
			robots.Retired = []seataccess.Retired{{Label: "old-token", Since: time.Unix(2, 0)}}
			in.Observed["robots"] = robots
		},
	}
	for i, change := range same {
		c := company()
		in := input(c)
		change(c, &in)
		got := capability.Take(in)
		if got.Digest() != base.Digest() || capability.YourAccess(got, nil) != capability.YourAccess(base, nil) {
			t.Errorf("variant %d moved the digest:\n%s\n%s", i, base.JSON(), got.JSON())
		}
	}
	c := company()
	atLevel(c, "admin")
	moved := capability.Take(input(c))
	if moved.Digest() == base.Digest() || capability.YourAccess(moved, nil) == capability.YourAccess(base, nil) {
		t.Errorf("a level change left the digest and the section as they were")
	}
	parsed, err := capability.Parse(base.JSON())
	if err != nil || parsed.Digest() != base.Digest() {
		t.Errorf("a parsed snapshot's digest moved: %v", err)
	}
}

// secret is a value no snapshot may ever hold.
func secret(t *testing.T) string {
	t.Helper()
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "sealed" + hex.EncodeToString(b)
}

// EVERY PLACE A CREDENTIAL LIVES IS FED ONE, and none reaches the snapshot,
// either section, or a change line.
func TestASnapshotHoldsNoCredential(t *testing.T) {
	t.Parallel()
	for range 32 {
		var planted []string
		plant := func() string {
			s := secret(t)
			planted = append(planted, s)
			return s
		}
		ref := func() string {
			s := strings.ToUpper(secret(t))
			planted = append(planted, s)
			return "${" + s + "}"
		}
		c := company()
		c.Integrations.SSH.Provisioning = &config.SSHProvisioning{CertificateAuthority: plant()}
		c.Integrations.Connections = map[string]config.Connection{"desk": {Settings: map[string]any{"key": ref()}}}
		c.SkillVariables = map[string]string{"TOKEN": plant()}
		c.MCPServers = []config.MCPServer{{Name: "sentry", Env: map[string]string{"KEY": plant()},
			Headers: map[string]string{"Authorization": ref()}}}
		c.Providers.Sandbox = &config.SandboxProvider{Setup: []config.SandboxSetupStep{{
			Name: "git-auth", Brief: "Git pushes with your own token.",
			Files:    map[string]string{"/home/.git-credentials": plant()},
			Env:      map[string]string{"GIT_TOKEN": ref()},
			Commands: []string{"git config --global credential.helper " + plant()},
		}}}
		c.Roles[0].Sandbox = &config.RoleSandbox{Env: map[string]string{"X": plant()},
			Setup: []config.SandboxSetupStep{{Name: "sre-tools", Files: map[string]string{"/a": plant()}}}}
		in := input(c)
		robots := in.Observed["robots"]
		robots.Credential = &seataccess.Credential{Variable: plant(), Others: []string{plant()}, By: plant()}
		robots.Retired = []seataccess.Retired{{Label: plant()}}
		in.Observed["robots"] = robots

		s := capability.Take(in)
		rendered := string(s.JSON()) + capability.YourAccess(s, nil) +
			capability.ChangesBlock(capability.Diff(capability.Snapshot{}, s)) +
			capability.ChangesBlock(capability.Diff(s, capability.Snapshot{}))
		for _, p := range planted {
			if strings.Contains(rendered, p) {
				t.Fatalf("a credential reached the snapshot or its text: %s\n%s", p, rendered)
			}
		}
		if !strings.Contains(string(s.JSON()), `"name":"git-auth"`) {
			t.Fatalf("the setup step's name is missing, so the property tested nothing: %s", s.JSON())
		}
	}
}

// told is the snapshot the SRE was last told, with the robots at level.
func told(level string) capability.Snapshot {
	c := company()
	atLevel(c, level)
	return capability.Take(input(c))
}

// A REVERT IS A CHANGE BACK, against what the seat was told; and two
// revisions that cancel out before the seat's next turn are no change.
func TestARevertIsToldAsAChangeBack(t *testing.T) {
	t.Parallel()
	changes := capability.Diff(told("admin"), told("build"))
	if len(changes) != 1 || changes[0].Kind != capability.ChangeLevel ||
		changes[0].Line != "Acme Robots: your Crewlet grant now sets your level to Build (was "+
			"Admin). Everything View does, plus starting a build." {
		t.Fatalf("changes = %+v, want the level back to Build", changes)
	}
	if changes := capability.Diff(told("build"), told("build")); len(changes) != 0 {
		t.Errorf("revisions that cancel out were told: %+v", changes)
	}
}

// A ROTATION IS NO CHANGE: a new credential at the same access.
func TestARotationIsNoChange(t *testing.T) {
	t.Parallel()
	before := capability.Take(input(company()))
	in := input(company())
	robots := in.Observed["robots"]
	robots.Credential = &seataccess.Credential{Variable: "ROBOTS_SEAT_SRE", MintedAt: time.Unix(86_400, 0)}
	in.Observed["robots"] = robots
	after := capability.Take(in)
	if changes := capability.Diff(before, after); len(changes) != 0 || before.Digest() != after.Digest() {
		t.Errorf("a rotation was a change: %+v", changes)
	}
}

func TestEveryKindOfChangeIsTold(t *testing.T) {
	t.Parallel()
	before, after := everyKind()
	changes := capability.Diff(before, after)
	var lines []string
	for _, ch := range changes {
		if !ch.Kind.Valid() {
			t.Errorf("change kind %q is not in the closed list", ch.Kind)
		}
		lines = append(lines, ch.Line)
	}
	want := []string{
		"Acme Hub: your Crewlet grant no longer gives Checks (was Read-only).",
		"Acme Hub: your Crewlet grant now gives Contents Read-only (was Read and write).",
		"Acme Hub: your Crewlet grant now lets you work in acme/docs.",
		"Acme Hub: your Crewlet grant no longer lets you work in acme/web.",
		"Acme Hub: Workflows Read and write is in your Crewlet grant and not in effect yet: an " +
			"owner has to accept the app's new permissions at Acme Hub.",
		"Acme Hub: Commit statuses Read-only is now in effect.",
		"Acme Robots: no longer in your Crewlet grant.",
		"SSH: you now have your own account at Read.",
		"New tool server: linear.",
		"sentry: 1 tool now needs a person's approval before each call (list_issues).",
		`Policy added: "Deploys need a person's approval."`,
		`Policy removed: "Every change is reviewed."`,
		"Box setup added: sre-tools.",
	}
	if !slices.Equal(lines, want) {
		t.Errorf("lines =\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
}

// everyKind is the SRE before and after a revision that moves one of each kind
// of change.
func everyKind() (before, after capability.Snapshot) {
	before = capability.Take(input(company()))
	c := company()
	delete(c.Roles[0].Integrations.Connections, "robots")
	c.Roles[0].Integrations.SSH = &config.RoleSSH{Enabled: on(), Level: "read"}
	narrowed(c, "acme/api", "acme/docs")
	c.Roles[0].Integrations.Connections["hub"].Permissions["contents"] = config.PermissionRead
	delete(c.Roles[0].Integrations.Connections["hub"].Permissions, "checks")
	c.Roles[0].Integrations.Connections["hub"].Permissions["workflows"] = config.PermissionWrite
	c.Policies = []string{"Only the SRE operates production.", "Deploys need a person's approval."}
	c.Providers.Sandbox = &config.SandboxProvider{Setup: []config.SandboxSetupStep{{Name: "sre-tools"}}}
	in := input(c)
	hub := in.Observed["hub"]
	hub.Ceiling = seataccess.Permissions{"contents": config.PermissionWrite, "checks": config.PermissionRead,
		"statuses": config.PermissionRead}
	in.Observed["hub"] = hub
	in.Observed[seataccess.LaneSSH] = seataccess.Observed{Exists: true, Enabled: true}
	in.Tools = []capability.ToolServer{{Server: "sentry", Approve: []string{"list_issues", "resolve_issue"}},
		{Server: "linear", Allow: []string{"search"}}}
	return before, capability.Take(in)
}

// THE BLOCK SAYS WHAT THE LINES REPLACE, and shows at most twenty of them.
func TestTheChangesBlockIsBounded(t *testing.T) {
	t.Parallel()
	if capability.ChangesBlock(nil) != "" {
		t.Error("no change rendered a block")
	}
	var changes []capability.Change
	for i := range 23 {
		changes = append(changes, capability.Change{Kind: capability.ChangePolicyAdded,
			Line: strings.Repeat("x", i)})
	}
	block := capability.ChangesBlock(changes)
	lines := strings.Split(block, "\n")
	if lines[0] != capability.ChangesHeading || len(lines) != 2+capability.MaxLines+1 {
		t.Fatalf("block has %d lines:\n%s", len(lines), block)
	}
	if got := lines[len(lines)-1]; got != `- (and 3 more changes: the rest is under "Your access")` {
		t.Errorf("tail = %q", got)
	}
	long := capability.Diff(capability.Snapshot{}, capability.Snapshot{V: 1,
		Policies: []capability.Policy{{Digest: "sha256:1", Text: strings.Repeat("policy words ", 60)}}})
	if len(long) != 1 || len(long[0].Line) > capability.MaxLineBytes {
		t.Errorf("a change line is past %d bytes: %d", capability.MaxLineBytes, len(long[0].Line))
	}
}

func TestATermOfAChangeIsWhatANoteNamesItBy(t *testing.T) {
	t.Parallel()
	level := capability.Change{Kind: capability.ChangeLevel, Vendor: "Acme Robots", Lane: "robots",
		From: "Build", To: "Admin"}
	if got := level.Terms(); !slices.Equal(got, []string{"Acme Robots", "robots", "Build", "Admin"}) {
		t.Errorf("level terms = %v", got)
	}
	scope := capability.Change{Kind: capability.ChangeScopeRemoved, Vendor: "SSH",
		Lane: "ssh", Items: []string{"web-1"}}
	if got := scope.Terms(); !slices.Equal(got, []string{"SSH", "web-1"}) {
		t.Errorf("scope terms = %v", got)
	}
	if got := (capability.Change{Kind: capability.ChangePolicyAdded, Vendor: "Policy"}).Terms(); got != nil {
		t.Errorf("a policy change has terms %v: no note is about a policy's access", got)
	}
}

// sshCompany is one whose SRE seat reads api-1, which runs containers, and
// not db-1.
func sshCompany() *config.Company {
	c := company()
	c.Integrations.SSH = &config.SSH{Enabled: true, Hosts: []config.SSHHost{
		{ID: "api-1", Address: "api-1.example.com", Containers: true},
		{ID: "db-1", Address: "db-1.example.com", ReadAllowlist: []string{"/usr/bin/psql --version"}},
	}}
	c.Roles[0].Integrations.SSH = &config.RoleSSH{Enabled: on(), Hosts: []string{"api-1"}}
	return c
}

// A SEAT IS TOLD THE READ COMMANDS EACH OF ITS HOSTS ADMITS, as it types them:
// bare program names, placeholders for the words a rule leaves open, and no
// host it was not granted.
//
// Mutation: drop the commands from the SSH lane and the section names hosts
// only, as before the seat could tell a refused spelling from a refused
// command.
func TestYourAccessListsEachHostsReadCommands(t *testing.T) {
	t.Parallel()
	in := input(sshCompany())
	in.Observed[seataccess.LaneSSH] = seataccess.Observed{Exists: true, Enabled: true}
	got := capability.YourAccess(capability.Take(in), nil)
	for _, want := range []string{"Read commands on api-1: `uptime`", "`sudo -n docker ps`",
		"`sudo -n docker logs --tail <n> <container>`", "`systemctl status <unit>`"} {
		if !strings.Contains(got, want) {
			t.Errorf("Your access does not say %q:\n%s", want, got)
		}
	}
	for _, never := range []string{"db-1", "psql", "/usr/bin/"} {
		if strings.Contains(got, never) {
			t.Errorf("Your access says %q:\n%s", never, got)
		}
	}
}

// A CHANGED ALLOWLIST IS TOLD BY THE NEXT SECTION AND IS NO CHANGE: the
// commands are part of the snapshot, so the seat is never left with a list
// its host no longer admits, and no change line is invented for it, nor a
// digest moved that a pending review is measured to.
//
// Mutation: leave the commands out of the snapshot's encoding and the
// snapshot stays put; digest them and the digest moves.
func TestAChangedAllowlistIsSaidAndIsNoChange(t *testing.T) {
	t.Parallel()
	in := input(sshCompany())
	in.Observed[seataccess.LaneSSH] = seataccess.Observed{Exists: true, Enabled: true}
	was := capability.Take(in)
	changed := sshCompany()
	changed.Integrations.SSH.Hosts[0].Containers = false
	in.Company = changed
	now := capability.Take(in)
	if string(was.JSON()) == string(now.JSON()) {
		t.Fatal("the host stopped admitting docker and the snapshot did not move")
	}
	if was.Digest() != now.Digest() {
		t.Error("the allowlist alone moved the digest, which unsettles a pending review")
	}
	if strings.Contains(capability.YourAccess(now, nil), "docker") {
		t.Error("Your access still lists docker after the host stopped admitting it")
	}
	if changes := capability.Diff(was, now); len(changes) != 0 {
		t.Errorf("an allowlist change is told as %+v", changes)
	}
	if again := capability.Take(in); again.Digest() != now.Digest() {
		t.Error("one access takes two digests")
	}
}

// AN AUDIENCE IS ONE OF THE TWO THIS BUILD WORDS LINES FOR: the seat and a
// person are valid, anything else is not, and a line is never worded for it.
//
// Mutation: word an unknown audience as the seat and a person reads "your".
func TestAnAudienceIsOneThisBuildWordsLinesFor(t *testing.T) {
	t.Parallel()
	for _, a := range []capability.Audience{capability.ForSeat, capability.ForPerson} {
		if !a.Valid() {
			t.Errorf("audience %q reads as not valid", a)
		}
	}
	for _, a := range []capability.Audience{"", "admin"} {
		if a.Valid() {
			t.Errorf("audience %q reads as valid", a)
		}
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("a change was worded for audience %q", a)
				}
			}()
			capability.DiffFor(told("admin"), told("build"), a)
		}()
	}
}

// A PERSON READS A CHANGE ABOUT THE SEAT, NOT ABOUT THEMSELVES: the same
// change worded for a person names the seat in the third person, from one
// formatter, and says the same facts.
//
// Mutation: hand a person the seat's own line and they read "your level".
func TestAPersonReadsAChangeAboutTheSeat(t *testing.T) {
	t.Parallel()
	seat := capability.DiffFor(told("admin"), told("build"), capability.ForSeat)
	person := capability.DiffFor(told("admin"), told("build"), capability.ForPerson)
	if len(seat) != 1 || len(person) != 1 || seat[0].Kind != person[0].Kind {
		t.Fatalf("the two audiences were told %+v and %+v, want one change each", seat, person)
	}
	if !strings.Contains(seat[0].Line, "your Crewlet grant now sets your level to Build (was Admin)") ||
		!strings.Contains(person[0].Line, "its Crewlet grant now sets its level to Build (was Admin)") {
		t.Errorf("the seat reads %q and a person %q", seat[0].Line, person[0].Line)
	}
	before, after := everyKind()
	lines := append(capability.DiffFor(capability.Take(input(company())), told("read"), capability.ForPerson),
		capability.DiffFor(before, after, capability.ForPerson)...)
	for _, c := range lines {
		for _, word := range []string{" you ", " your ", "you are", "you now", "to you", " you."} {
			if strings.Contains(" "+c.Line+" ", word) {
				t.Errorf("a person's line %q says %q", c.Line, strings.TrimSpace(word))
			}
		}
	}
}
